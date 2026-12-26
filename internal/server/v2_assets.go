package server

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/v2store"
)

const maxPhotoImportBytes = 20 << 20 // 20 MiB per single image upload

var storageComponentRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// v2ImportHooks are deterministic test injection points for recovery tests.
type v2ImportHooks struct {
	beforeRename           func(tmpPath, finalPath string) error
	afterPlaceBeforeCommit func(tx *v2store.WriteTx) error
}

// managedAlbumHistory permits owner-checked receipt replay after deletion.
// New writes still require an active profile in the write transaction.
func (v *V2Service) managedAlbumHistory(id *v2Identity, albumID string) (*v2store.CharacterRow, error) {
	album, err := v.store.GetAlbumHistory(albumID)
	if err != nil {
		return nil, err
	}
	if id.kind != "admin" || !id.managesSpace(album.OwnerID) {
		return nil, v2store.ErrNotFound
	}
	return album, nil
}

var (
	errSourceConflict       = errors.New("source conflict")
	errReplaceTargetMissing = errors.New("replace target missing")
	errStorageConflict      = errors.New("storage conflict")
)

type v2RequestError struct {
	status int
	code   string
	field  string
	reason string
}

func requestErr(status int, code, field, reason string) *v2RequestError {
	return &v2RequestError{status: status, code: code, field: field, reason: reason}
}

func (e *v2RequestError) write(w http.ResponseWriter) {
	if e == nil {
		return
	}
	writeV2ErrorFull(w, e.status, e.code, false, e.field, e.reason)
}

// findManagerAlbum resolves an album in any space managed by the caller.
func (v *V2Service) findManagerAlbum(id *v2Identity, albumID string) (*v2store.CharacterRow, error) {
	for _, spaceID := range id.sortedSpaces() {
		row, err := v.store.GetCharacterByAlbum(spaceID, albumID)
		if err == nil && row.AlbumID.Valid {
			return row, nil
		}
		if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return nil, err
		}
	}
	return nil, v2store.ErrNotFound
}

func parseScopes(raw string) map[string]struct{} {
	out := map[string]struct{}{}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return out
	}
	for _, s := range list {
		out[strings.TrimSpace(s)] = struct{}{}
	}
	return out
}

// scopesAllow reports whether a live grant scope set satisfies requiredScope.
// Common equivalent names are accepted for import/read/deliver so existing host
// bindings keep working, while an empty or unrelated scope set (for example an
// import-only binding) never authorizes delivery operations.
func scopesAllow(scopes map[string]struct{}, requiredScope string) bool {
	if requiredScope == "" {
		return true
	}
	if _, ok := scopes[requiredScope]; ok {
		return true
	}
	var alts []string
	switch requiredScope {
	case "import":
		alts = []string{"write", "publish", "upload"}
	case "read":
		alts = []string{"search", "view"}
	case "deliver":
		// Delivery/share operations need an explicit share-capable grant.
		// Read-only grants (["read"]) must not authorize delivery.
		alts = []string{"share"}
	case "generate":
		// Generation requests are a separate explicit capability; read/deliver
		// grants never imply generation permission.
		alts = []string{"request_image", "generation", "image_request"}
	}
	for _, name := range alts {
		if _, ok := scopes[name]; ok {
			return true
		}
	}
	return false
}

// grantScopesAllowDeliver checks the persisted scopes_json of a live grant
// inside a write transaction using the same delivery scope rules as reads.
func grantScopesAllowDeliver(scopesJSON string) bool {
	return scopesAllow(parseScopes(scopesJSON), "deliver")
}

// authorizePhotoAlbum verifies album access for admin or bound host and
// checks the required scope. Hidden/unrelated albums are reported as 404.
func (v *V2Service) authorizePhotoAlbum(w http.ResponseWriter, id *v2Identity, albumID, requiredScope string) (*v2store.CharacterRow, bool) {
	if id.kind == "unbound_host" {
		writeV2Error(w, http.StatusForbidden, "binding_required")
		return nil, false
	}
	if id.kind == "admin" {
		lookup := v.findManagerAlbum
		if requiredScope == "import" {
			lookup = v.managedAlbumHistory
		}
		row, err := lookup(id, albumID)
		if errors.Is(err, v2store.ErrNotFound) {
			writeV2Error(w, http.StatusNotFound, "not_found")
			return nil, false
		}
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return nil, false
		}
		return row, true
	}
	if id.kind == "host" {
		row, err := v.store.GetCharacterByAlbum(id.binding.OwnerID, albumID)
		if errors.Is(err, v2store.ErrNotFound) || err == nil && !row.AlbumID.Valid {
			writeV2Error(w, http.StatusNotFound, "not_found")
			return nil, false
		}
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return nil, false
		}
		grants, err := v.store.ListLiveGrants(id.binding.BindingID)
		if err != nil {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
			return nil, false
		}
		var scopes map[string]struct{}
		granted := false
		for _, g := range grants {
			if g.AlbumID == albumID && g.OwnerID == row.OwnerID {
				granted = true
				scopes = parseScopes(g.Scopes)
				break
			}
		}
		if !granted {
			// A binding with empty or revoked grants cannot tell whether this
			// album exists in a space it has no access to.
			writeV2Error(w, http.StatusNotFound, "not_found")
			return nil, false
		}
		if !scopesAllow(scopes, requiredScope) {
			writeV2Error(w, http.StatusForbidden, "forbidden")
			return nil, false
		}
		return row, true
	}
	writeV2Error(w, http.StatusForbidden, "forbidden")
	return nil, false
}

type v2ImportRequest struct {
	SourceRef        string
	Purpose          string
	Sha256           string
	VisualSummary    string
	CharacterNote    string
	OutfitID         string
	SceneID          string
	CameraID         string
	SceneTag         string
	Room             string
	TimeSlot         string
	View             string
	MediaType        string
	ReferenceKind    string
	Tags             []string
	PhotoID          string
	ReplaceVersionID string
	Replace          bool
	DeclaredSummary  bool
}

type normalizedImport struct {
	SourceRef        string   `json:"source_ref"`
	Purpose          string   `json:"purpose"`
	Sha256           string   `json:"sha256"`
	VisualSummary    string   `json:"visual_summary"`
	CharacterNote    string   `json:"character_note"`
	OutfitID         string   `json:"outfit_id"`
	SceneID          string   `json:"scene_id"`
	CameraID         string   `json:"camera_id"`
	SceneTag         string   `json:"scene_tag"`
	Room             string   `json:"room"`
	TimeSlot         string   `json:"time_slot"`
	View             string   `json:"view"`
	MediaType        string   `json:"media_type"`
	ReferenceKind    string   `json:"reference_kind"`
	Tags             []string `json:"tags"`
	PhotoID          string   `json:"photo_id"`
	ReplaceVersionID string   `json:"replace_version_id"`
	Replace          bool     `json:"replace"`
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validText(s string, maxRunes int) bool {
	if utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	if strings.ContainsRune(s, '\x00') {
		return false
	}
	return true
}

func normalizeOptionalString(field, raw string, maxLen int) (string, *v2RequestError) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", nil
	}
	if len(val) > maxLen || strings.ContainsRune(val, '\x00') {
		return "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", field, "invalid value")
	}
	return val, nil
}

var allowedImportFields = map[string]bool{
	"file": true, "media": true, "image": true,
	"source_ref": true, "source": true, "purpose": true,
	"sha256": true, "digest": true, "visual_summary": true, "summary": true,
	"character_note": true, "outfit_id": true, "scene_id": true,
	"camera_id": true, "scene_tag": true, "room": true, "time_slot": true,
	"view": true, "media_type": true, "tags": true, "reference_kind": true,
	"photo_id": true, "replace_photo_id": true, "target_photo_id": true,
	"replace_version_id": true, "replaces_version_id": true,
	"replace": true,
}

func isUploadFileField(name string) bool {
	return name == "file" || name == "media" || name == "image"
}

func singleFormField(fields map[string][]string, canonical string, names ...string) (string, *v2RequestError) {
	found := ""
	count := 0
	for _, name := range names {
		for _, val := range fields[name] {
			count++
			found = val
		}
	}
	if count > 1 {
		return "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", canonical, "duplicate field")
	}
	return found, nil
}

func parseTagValues(values []string) ([]string, *v2RequestError) {
	seen := map[string]struct{}{}
	var tags []string
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		var list []string
		if strings.HasPrefix(raw, "[") {
			if err := json.Unmarshal([]byte(raw), &list); err != nil {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "tags", "must be a string array or comma separated")
			}
		} else if strings.Contains(raw, ",") {
			list = strings.Split(raw, ",")
		} else {
			list = []string{raw}
		}
		for _, t := range list {
			t = strings.TrimSpace(t)
			if t == "" {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "tags", "empty tag")
			}
			if len(t) > 64 || strings.ContainsRune(t, '\x00') {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "tags", "invalid tag")
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			tags = append(tags, t)
		}
	}
	if tags == nil {
		tags = []string{}
	}
	if len(tags) > 50 {
		return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "tags", "too many tags")
	}
	sort.Strings(tags)
	return tags, nil
}

func parseImportMultipart(w http.ResponseWriter, r *http.Request) (*v2ImportRequest, []byte, *v2RequestError) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		return nil, nil, requestErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "", "multipart/form-data required")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoImportBytes+2<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "", "invalid multipart body")
	}
	fields := map[string][]string{}
	var fileData []byte
	fileCount := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return nil, nil, requestErr(http.StatusRequestEntityTooLarge, "payload_too_large", "", "upload too large")
			}
			return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "", "invalid multipart body")
		}
		name := part.FormName()
		if !allowedImportFields[name] {
			_ = part.Close()
			return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", name, "unknown field")
		}
		if isUploadFileField(name) {
			fileCount++
			if fileCount > 1 {
				_ = part.Close()
				return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "file", "exactly one file is required")
			}
			data, readErr := io.ReadAll(io.LimitReader(part, maxPhotoImportBytes+1))
			_ = part.Close()
			if readErr != nil {
				return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "file", "could not read file")
			}
			if len(data) > maxPhotoImportBytes {
				return nil, nil, requestErr(http.StatusRequestEntityTooLarge, "payload_too_large", "file", "file too large")
			}
			fileData = data
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(part, 64<<10+1))
		_ = part.Close()
		if readErr != nil || len(data) > 64<<10 {
			return nil, nil, requestErr(http.StatusRequestEntityTooLarge, "payload_too_large", name, "field too large")
		}
		fields[name] = append(fields[name], string(data))
	}
	if fileCount != 1 || len(fileData) == 0 {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "file", "exactly one nonempty file is required")
	}

	req := &v2ImportRequest{}
	var rerr *v2RequestError
	rawSource, rerr := singleFormField(fields, "source_ref", "source_ref", "source")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.SourceRef = strings.TrimSpace(rawSource)
	if req.SourceRef == "" || len(req.SourceRef) > 256 || strings.ContainsRune(req.SourceRef, '\x00') {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "source_ref", "required stable source reference")
	}
	rawPurpose, rerr := singleFormField(fields, "purpose", "purpose")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.Purpose = strings.TrimSpace(rawPurpose)
	if req.Purpose != "daily" && req.Purpose != "try_on" && req.Purpose != "reference" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "purpose", "must be daily, try_on or reference")
	}
	rawSha, rerr := singleFormField(fields, "sha256", "sha256", "digest")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.Sha256 = strings.ToLower(strings.TrimSpace(rawSha))
	if !isSHA256Hex(req.Sha256) {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "sha256", "64 hex characters required")
	}
	rawSummary, rerr := singleFormField(fields, "visual_summary", "visual_summary", "summary")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.VisualSummary = strings.TrimSpace(rawSummary)
	req.DeclaredSummary = rawSummary != ""
	if req.VisualSummary != "" && !validText(req.VisualSummary, 2000) {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "visual_summary", "must be 1..2000 characters")
	}
	if req.Purpose == "daily" && req.VisualSummary == "" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "visual_summary", "required for daily photos")
	}
	rawNote, rerr := singleFormField(fields, "character_note", "character_note")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.CharacterNote = strings.TrimSpace(rawNote)
	if req.CharacterNote != "" && !validText(req.CharacterNote, 1000) {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "character_note", "must be 1..1000 characters")
	}
	rawOutfit, rerr := singleFormField(fields, "outfit_id", "outfit_id")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.OutfitID, rerr = normalizeOptionalString("outfit_id", rawOutfit, 128); rerr != nil {
		return nil, nil, rerr
	}
	if req.Purpose == "try_on" && req.OutfitID == "" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "outfit_id", "required for try_on images")
	}
	rawSceneID, rerr := singleFormField(fields, "scene_id", "scene_id")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.SceneID, rerr = normalizeOptionalString("scene_id", rawSceneID, 128); rerr != nil {
		return nil, nil, rerr
	}
	rawCamera, rerr := singleFormField(fields, "camera_id", "camera_id")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.CameraID, rerr = normalizeOptionalString("camera_id", rawCamera, 128); rerr != nil {
		return nil, nil, rerr
	}
	rawSceneTag, rerr := singleFormField(fields, "scene_tag", "scene_tag")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.SceneTag, rerr = normalizeOptionalString("scene_tag", rawSceneTag, 128); rerr != nil {
		return nil, nil, rerr
	}
	rawRoom, rerr := singleFormField(fields, "room", "room")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.Room, rerr = normalizeOptionalString("room", rawRoom, 128); rerr != nil {
		return nil, nil, rerr
	}
	rawSlot, rerr := singleFormField(fields, "time_slot", "time_slot")
	if rerr != nil {
		return nil, nil, rerr
	}
	if req.TimeSlot, rerr = normalizeOptionalString("time_slot", rawSlot, 128); rerr != nil {
		return nil, nil, rerr
	}
	rawView, rerr := singleFormField(fields, "view", "view")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.View = strings.TrimSpace(rawView)
	if req.View != "" && req.View != "mirror" && req.View != "selfie" && req.View != "pov" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "view", "must be mirror, selfie or pov")
	}
	rawMedia, rerr := singleFormField(fields, "media_type", "media_type")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.MediaType = strings.TrimSpace(rawMedia)
	if req.MediaType != "" && req.MediaType != "image" && req.MediaType != "gif" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "media_type", "must be image or gif")
	}
	rawKind, rerr := singleFormField(fields, "reference_kind", "reference_kind")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.ReferenceKind = strings.TrimSpace(rawKind)
	if req.Purpose == "reference" {
		if req.ReferenceKind == "camera" || req.ReferenceKind == "scene" || req.ReferenceKind == "camera_reference" || req.ReferenceKind == "scene_reference" {
			req.ReferenceKind = "scene_camera"
		}
		if req.ReferenceKind == "" && (req.SceneID != "" || req.CameraID != "") {
			req.ReferenceKind = "scene_camera"
		}
		if req.ReferenceKind != "" {
			switch req.ReferenceKind {
			case "character_art", "face", "style_anchor", "outfit", "scene_camera":
			default:
				return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "reference_kind", "unknown reference kind")
			}
		}
		if req.ReferenceKind == "scene_camera" || req.SceneID != "" || req.CameraID != "" {
			if req.SceneID == "" {
				return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "scene_id", "required for camera reference")
			}
			if req.CameraID == "" {
				return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "camera_id", "required for camera reference")
			}
			req.ReferenceKind = "scene_camera"
		}
	} else if req.ReferenceKind != "" || req.SceneID != "" || req.CameraID != "" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "reference_kind", "only valid for reference images")
	}
	if tags, tagErr := parseTagValues(fields["tags"]); tagErr != nil {
		return nil, nil, tagErr
	} else {
		req.Tags = tags
	}
	rawPhoto, rerr := singleFormField(fields, "photo_id", "photo_id", "replace_photo_id", "target_photo_id")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.PhotoID = strings.TrimSpace(rawPhoto)
	if req.PhotoID != "" && (len(req.PhotoID) > 128 || strings.ContainsAny(req.PhotoID, " /\t\r\n\x00")) {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "photo_id", "invalid photo id")
	}
	rawReplaceVer, rerr := singleFormField(fields, "replace_version_id", "replace_version_id", "replaces_version_id")
	if rerr != nil {
		return nil, nil, rerr
	}
	req.ReplaceVersionID = strings.TrimSpace(rawReplaceVer)
	if req.ReplaceVersionID != "" && (len(req.ReplaceVersionID) > 128 || strings.ContainsAny(req.ReplaceVersionID, " /\t\r\n\x00")) {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "replace_version_id", "invalid version id")
	}
	if req.PhotoID != "" && req.ReplaceVersionID != "" {
		return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "photo_id", "provide either photo_id or replace_version_id")
	}
	rawReplace, rerr := singleFormField(fields, "replace", "replace")
	if rerr != nil {
		return nil, nil, rerr
	}
	if strings.TrimSpace(rawReplace) != "" {
		v, err := strconv.ParseBool(strings.TrimSpace(rawReplace))
		if err != nil {
			return nil, nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "replace", "must be boolean")
		}
		req.Replace = v
	}
	if req.Replace && req.PhotoID == "" {
		// Same source may resolve the replacement target; otherwise handled
		// inside the transaction as a missing explicit target.
	}
	return req, fileData, nil
}

func formatExtension(format string) (string, string, bool) {
	switch format {
	case "png":
		return ".png", "image/png", true
	case "jpeg":
		return ".jpg", "image/jpeg", true
	case "webp":
		return ".webp", "image/webp", true
	case "gif":
		return ".gif", "image/gif", true
	default:
		return "", "", false
	}
}

func assetStorageRef(ownerID, characterID, purpose, sha, ext string) string {
	return "storage/" + ownerID + "/" + characterID + "/assets/" + purpose + "/" + sha + ext
}

var storageFileRe = regexp.MustCompile(`^[a-f0-9]{64}\.(png|jpg|webp|gif)$`)

func (v *V2Service) assetDirPath(ownerID, characterID, purpose string) (string, error) {
	if !storageComponentRe.MatchString(ownerID) || !storageComponentRe.MatchString(characterID) || !storageComponentRe.MatchString(purpose) {
		return "", fmt.Errorf("unsafe storage component")
	}
	return v.resolveStorageRefParts([]string{"storage", ownerID, characterID, "assets", purpose})
}

func (v *V2Service) assetAbsPath(ownerID, characterID, purpose, filename string) (string, error) {
	if !storageComponentRe.MatchString(ownerID) || !storageComponentRe.MatchString(characterID) || !storageComponentRe.MatchString(purpose) {
		return "", fmt.Errorf("unsafe storage component")
	}
	if !storageFileRe.MatchString(filename) {
		return "", fmt.Errorf("unsafe storage file name")
	}
	return v.resolveStorageRefParts([]string{"storage", ownerID, characterID, "assets", purpose, filename})
}

func (v *V2Service) resolveStorageRefParts(parts []string) (string, error) {
	if len(parts) == 0 {
		return "", fmt.Errorf("empty storage path")
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "/\\\x00") {
			return "", fmt.Errorf("unsafe storage path segment")
		}
	}
	return media.UnlinkedPath(v.dataDir, parts...)
}

func (v *V2Service) resolveStoredAsset(row *v2store.AssetRow) (string, error) {
	if !row.StorageRef.Valid || strings.TrimSpace(row.StorageRef.String) == "" {
		return "", fmt.Errorf("missing storage ref")
	}
	parts := strings.Split(row.StorageRef.String, "/")
	if len(parts) != 6 || parts[0] != "storage" || parts[1] != row.OwnerID || parts[2] != row.CharacterID || parts[3] != "assets" {
		return "", fmt.Errorf("storage ref does not belong to asset scope")
	}
	if !storageComponentRe.MatchString(parts[4]) || !storageFileRe.MatchString(parts[5]) {
		return "", fmt.Errorf("invalid storage ref components")
	}
	return v.resolveStorageRefParts(parts)
}

func pathStrictlyWithin(root, target string) bool {
	absRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(filepath.Clean(target))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func (v *V2Service) removeManagedAssetFile(storageRef, absPath string) {
	if v == nil || strings.TrimSpace(v.dataDir) == "" || strings.TrimSpace(absPath) == "" {
		return
	}
	storageRoot, err := media.UnlinkedPath(v.dataDir, "storage")
	if err != nil {
		return
	}
	if !pathStrictlyWithin(storageRoot, absPath) {
		if v.logger != nil {
			v.logger.Warn("v2 refusing to remove path outside managed storage root", "storage_ref", storageRef)
		}
		return
	}
	if err := os.Remove(absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		if v.logger != nil {
			v.logger.Warn("v2 failed to remove managed asset file", "storage_ref", storageRef, "error", err.Error())
		}
	}
}

// cleanupUnreferencedAssetFile removes a newly placed asset file after a
// failed/rolled-back write transaction only if no non-purged DB row references
// storageRef.
func (v *V2Service) cleanupUnreferencedAssetFile(storageRef, absPath string) {
	if v == nil || v.store == nil || strings.TrimSpace(storageRef) == "" {
		return
	}
	refs, err := v.store.CountAssetFileReferences(storageRef)
	if err != nil {
		if v.logger != nil {
			v.logger.Warn("v2 rollback reference check failed", "storage_ref", storageRef, "error", err.Error())
		}
		return
	}
	if refs == 0 {
		v.removeManagedAssetFile(storageRef, absPath)
	}
}

func (v *V2Service) ensureAssetDir(ownerID, characterID, purpose string) (string, error) {
	dir, err := v.assetDirPath(ownerID, characterID, purpose)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	resolved, err := media.UnlinkedPath(v.dataDir, "storage", ownerID, characterID, "assets", purpose)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

func stageImportFile(dir string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".import-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func digestFileMatches(path, expectedSha string, expectedFormat string, rejectAnimated bool) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expectedSha {
		return false
	}
	info, err := media.ValidateImageBytes(data, "", rejectAnimated)
	if err != nil {
		return false
	}
	if expectedFormat != "" && info.Format != expectedFormat {
		return false
	}
	return true
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func importMatchesAsset(a *v2store.AssetRow, req *v2ImportRequest) bool {
	if a.Purpose != req.Purpose || a.Sha256 != req.Sha256 || a.MediaType != req.MediaType ||
		a.VisualSummary != req.VisualSummary || !stringSlicesEqual(a.Tags, req.Tags) {
		return false
	}
	nullEq := func(ns sql.NullString, value string) bool {
		v := strings.TrimSpace(value)
		if v == "" {
			return !ns.Valid || ns.String == ""
		}
		return ns.Valid && ns.String == v
	}
	if !nullEq(a.CharacterNote, req.CharacterNote) || !nullEq(a.OutfitID, req.OutfitID) ||
		!nullEq(a.Room, req.Room) || !nullEq(a.TimeSlot, req.TimeSlot) ||
		!nullEq(a.SceneTag, req.SceneTag) || !nullEq(a.View, req.View) ||
		!nullEq(a.CameraID, req.CameraID) || !nullEq(a.ReferenceKind, req.ReferenceKind) {
		return false
	}
	if req.Purpose == "reference" && req.ReferenceKind == "scene_camera" && !nullEq(a.RefTargetID, req.SceneID) {
		return false
	}
	return true
}

// --- R07 · POST /v2/albums/{album_id}/photo-versions -------------------------------

func (v *V2Service) handleImportPhotoVersion(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "import")
	if !ok {
		return
	}

	req, fileData, rerr := parseImportMultipart(w, r)
	if rerr != nil {
		rerr.write(w)
		return
	}
	// Validate actual content and recompute SHA-256 before any write.
	info, err := media.ValidateImageBytes(fileData, "", false)
	if err != nil {
		writeV2ErrorFull(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "file", "invalid or unsupported image")
		return
	}
	if info.Format == "webp" && info.Animated {
		writeV2ErrorFull(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "file", "animated webp is not supported")
		return
	}
	ext, _, okFormat := formatExtension(info.Format)
	if !okFormat {
		writeV2ErrorFull(w, http.StatusUnsupportedMediaType, "unsupported_media_type", false, "file", "unsupported image format")
		return
	}
	detectedMediaType := "image"
	if info.Format == "gif" && info.Animated {
		detectedMediaType = "gif"
	}
	if req.MediaType != "" && req.MediaType != detectedMediaType {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "media_type", "does not match uploaded image")
		return
	}
	req.MediaType = detectedMediaType
	digest := sha256.Sum256(fileData)
	actualSha := hex.EncodeToString(digest[:])
	if actualSha != req.Sha256 {
		writeV2ErrorFull(w, http.StatusUnprocessableEntity, "invalid_argument", false, "sha256", "content digest mismatch")
		return
	}

	normalized := normalizedImport{
		SourceRef: req.SourceRef, Purpose: req.Purpose, Sha256: req.Sha256,
		VisualSummary: req.VisualSummary, CharacterNote: req.CharacterNote,
		OutfitID: req.OutfitID, SceneID: req.SceneID, CameraID: req.CameraID,
		SceneTag: req.SceneTag, Room: req.Room, TimeSlot: req.TimeSlot,
		View: req.View, MediaType: req.MediaType, ReferenceKind: req.ReferenceKind,
		Tags: req.Tags, PhotoID: req.PhotoID, ReplaceVersionID: req.ReplaceVersionID, Replace: req.Replace,
	}
	fp := v2store.Fingerprint("POST", "/v2/albums/"+albumID+"/photo-versions", canonicalJSON(normalized), "")
	principal := id.principalKey()

	// Replay probe after identity/resource authorization and before staging.
	if existing, replayed, err := v.store.LookupReceipt(principal, key, fp); err != nil {
		if errors.Is(err, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		v.respondImportReplay(w, album, albumID, v2ReplayReceipt{TargetID: existing.TargetID, ResultCode: existing.ResultCode})
		return
	}

	if album.DeletedMs.Valid || album.PurgedMs.Valid {
		writeV2Error(w, 404, "not_found")
		return
	}

	// Stage bytes in the same directory as the final immutable file.
	stagingDir, err := v.ensureAssetDir(album.OwnerID, album.CharacterID, req.Purpose)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	tmpPath, err := stageImportFile(stagingDir, fileData)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = os.Remove(tmpPath) }()

	storageRef := assetStorageRef(album.OwnerID, album.CharacterID, req.Purpose, req.Sha256, ext)
	finalPath, err := v.assetAbsPath(album.OwnerID, album.CharacterID, req.Purpose, req.Sha256+ext)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}

	// Pre-verify any already-existing content-addressed target file outside
	// BEGIN IMMEDIATE so disk reads/image decoding do not hold the write lock.
	var preFinalStat os.FileInfo
	preFinalMatches := false
	if st, serr := os.Stat(finalPath); serr == nil {
		preFinalStat = st
		preFinalMatches = digestFileMatches(finalPath, req.Sha256, info.Format, false)
	}

	placedFinal := false
	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   principal,
			IdempotencyKey: key,
			Action:         "photo.import",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			placedFinal = false
			if _, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID); err != nil {
				return v2store.ExecOutcome{}, err
			}
			now := v2store.NowMs()
			reuseOutcome := func(versionID string) (v2store.ExecOutcome, error) {
				return v2store.ExecOutcome{
					Decision: v2store.DecisionApplied, TargetType: "photo_version",
					TargetID: versionID, ResultCode: "reused",
				}, nil
			}
			explicitReplace := req.Replace || req.PhotoID != "" || req.ReplaceVersionID != ""
			sourceMapping, mapErr := v.store.GetSourceMappingTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef)
			if mapErr != nil && !errors.Is(mapErr, v2store.ErrNotFound) {
				return v2store.ExecOutcome{}, mapErr
			}
			var mapped *v2store.AssetRow
			if mapErr == nil {
				var err error
				mapped, err = v.store.GetAssetForUpdateTx(tx, album.OwnerID, album.CharacterID, albumID, sourceMapping.VersionID)
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				if !mapped.PurgedMs.Valid {
					if sourceMapping.Fingerprint == fp {
						return reuseOutcome(mapped.VersionID)
					}
					if !explicitReplace {
						return v2store.ExecOutcome{}, errSourceConflict
					}
				}
			}

			var targetPhoto string
			explicitTarget := false
			if req.PhotoID != "" {
				targetPhoto = req.PhotoID
				explicitTarget = true
			} else if req.ReplaceVersionID != "" {
				oldRow, verr := v.store.GetAssetForUpdateTx(tx, album.OwnerID, album.CharacterID, albumID, req.ReplaceVersionID)
				if verr != nil {
					return v2store.ExecOutcome{}, verr
				}
				targetPhoto = oldRow.PhotoID
				explicitTarget = true
			} else if mapped != nil {
				// A retired source has no replacement target or legacy fallback.
				if !mapped.PurgedMs.Valid {
					targetPhoto = mapped.PhotoID
					explicitTarget = true
				}
			} else {
				// Legacy rows imported before source mapping receipts existed:
				// fall back to the existing source_ref on assets, then persist
				// a mapping so later key changes/restarts stay protected.
				if existingSource, serr := v.store.FindAssetBySourceRefTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef); serr == nil {
					if existingSource.Availability == "current" && importMatchesAsset(existingSource, req) {
						if uerr := v.store.UpsertSourceMappingTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef, fp, existingSource.VersionID, now); uerr != nil {
							return v2store.ExecOutcome{}, uerr
						}
						return reuseOutcome(existingSource.VersionID)
					}
					if !req.Replace {
						return v2store.ExecOutcome{}, errSourceConflict
					}
					targetPhoto = existingSource.PhotoID
					explicitTarget = true
				} else if !errors.Is(serr, v2store.ErrNotFound) {
					return v2store.ExecOutcome{}, serr
				} else if req.Replace {
					return v2store.ExecOutcome{}, errReplaceTargetMissing
				}
			}
			if !explicitTarget {
				// Same purpose + same content from another source reuses the
				// existing version; each source keeps its own persisted mapping
				// and fingerprint independent of request keys.
				if current, ferr := v.store.FindCurrentAssetByContentTx(tx, album.OwnerID, album.CharacterID, albumID, req.Purpose, req.Sha256); ferr == nil {
					if uerr := v.store.UpsertSourceMappingTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef, fp, current.VersionID, now); uerr != nil {
						return v2store.ExecOutcome{}, uerr
					}
					return reuseOutcome(current.VersionID)
				} else if !errors.Is(ferr, v2store.ErrNotFound) {
					return v2store.ExecOutcome{}, ferr
				}
			}
			if targetPhoto != "" {
				exists, perr := v.store.PhotoExistsTx(tx, album.OwnerID, album.CharacterID, albumID, targetPhoto)
				if perr != nil {
					return v2store.ExecOutcome{}, perr
				}
				if !exists {
					return v2store.ExecOutcome{}, v2store.ErrNotFound
				}
				if current, cerr := v.store.GetCurrentAssetForPhotoTx(tx, album.OwnerID, album.CharacterID, albumID, targetPhoto); cerr == nil {
					if importMatchesAsset(current, req) {
						if uerr := v.store.UpsertSourceMappingTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef, fp, current.VersionID, now); uerr != nil {
							return v2store.ExecOutcome{}, uerr
						}
						return reuseOutcome(current.VersionID)
					}
				} else if !errors.Is(cerr, v2store.ErrNotFound) {
					return v2store.ExecOutcome{}, cerr
				}
				if aerr := v.store.ArchiveCurrentForPhotoTx(tx, album.OwnerID, album.CharacterID, albumID, targetPhoto, now); aerr != nil {
					return v2store.ExecOutcome{}, aerr
				}
			} else {
				targetPhoto = v2store.NewID("p")
			}
			versionID := v2store.NewID("v")

			if st, statErr := os.Stat(finalPath); statErr == nil {
				matched := false
				if preFinalStat != nil && st.Size() == preFinalStat.Size() && st.ModTime().Equal(preFinalStat.ModTime()) {
					matched = preFinalMatches
				} else {
					matched = digestFileMatches(finalPath, req.Sha256, info.Format, false)
				}
				if !matched {
					return v2store.ExecOutcome{}, errStorageConflict
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return v2store.ExecOutcome{}, statErr
			} else {
				if v.importHooks.beforeRename != nil {
					if herr := v.importHooks.beforeRename(tmpPath, finalPath); herr != nil {
						return v2store.ExecOutcome{}, herr
					}
				}
				if renameErr := os.Rename(tmpPath, finalPath); renameErr != nil {
					// A concurrent writer may have placed the same content first.
					if !digestFileMatches(finalPath, req.Sha256, info.Format, false) {
						return v2store.ExecOutcome{}, renameErr
					}
				} else {
					placedFinal = true
				}
			}

			row := v2store.AssetRow{
				VersionID: versionID, OwnerID: album.OwnerID, CharacterID: album.CharacterID,
				AlbumID: sql.NullString{String: albumID, Valid: true}, PhotoID: targetPhoto,
				Sha256: req.Sha256, StorageRef: sql.NullString{String: storageRef, Valid: true},
				MediaType: req.MediaType, Purpose: req.Purpose,
				View:          sql.NullString{String: req.View, Valid: req.View != ""},
				Room:          sql.NullString{String: req.Room, Valid: req.Room != ""},
				TimeSlot:      sql.NullString{String: req.TimeSlot, Valid: req.TimeSlot != ""},
				SceneTag:      sql.NullString{String: req.SceneTag, Valid: req.SceneTag != ""},
				OutfitID:      sql.NullString{String: req.OutfitID, Valid: req.OutfitID != ""},
				CameraID:      sql.NullString{String: req.CameraID, Valid: req.CameraID != ""},
				ReferenceKind: sql.NullString{String: req.ReferenceKind, Valid: req.ReferenceKind != ""},
				RefTargetID: func() sql.NullString {
					if req.Purpose == "reference" && req.ReferenceKind == "scene_camera" {
						return sql.NullString{String: req.SceneID, Valid: true}
					}
					return sql.NullString{}
				}(),
				SourceRef: req.SourceRef, VisualSummary: req.VisualSummary,
				CharacterNote: sql.NullString{String: req.CharacterNote, Valid: req.CharacterNote != ""},
				Availability:  "current", Revision: 1, Tags: req.Tags, CreatedMs: now, UpdatedMs: now,
			}
			if ierr := v.store.InsertAsset(tx, row); ierr != nil {
				return v2store.ExecOutcome{}, ierr
			}
			if uerr := v.store.UpsertSourceMappingTx(tx, album.OwnerID, album.CharacterID, albumID, req.SourceRef, fp, versionID, now); uerr != nil {
				return v2store.ExecOutcome{}, uerr
			}
			if explicitTarget {
				var photo, version any
				if req.Purpose == "daily" || req.Purpose == "try_on" {
					photo, version = targetPhoto, versionID
				}
				if _, err := tx.Tx().Exec(`UPDATE characters SET cover_photo_id=?,cover_version_id=?,profile_revision=profile_revision+1,updated_ms=?
					WHERE owner_id=? AND character_id=? AND cover_photo_id=?`, photo, version, now, album.OwnerID, album.CharacterID, targetPhoto); err != nil {
					return v2store.ExecOutcome{}, err
				}
			}
			if v.importHooks.afterPlaceBeforeCommit != nil {
				if herr := v.importHooks.afterPlaceBeforeCommit(tx); herr != nil {
					return v2store.ExecOutcome{}, herr
				}
			}
			return v2store.ExecOutcome{
				Decision: v2store.DecisionApplied, TargetType: "photo_version",
				TargetID: versionID, ResultCode: "created",
			}, nil
		},
	)
	if err != nil && placedFinal {
		v.cleanupUnreferencedAssetFile(storageRef, finalPath)
	}
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, errSourceConflict):
		writeV2ErrorFull(w, http.StatusConflict, "content_conflict", false, "source_ref", "source already mapped to different content; explicit replacement required")
		return
	case errors.Is(err, errReplaceTargetMissing):
		writeV2ErrorFull(w, http.StatusNotFound, "not_found", false, "photo_id", "replacement target not found")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case errors.Is(err, errStorageConflict):
		writeV2Error(w, http.StatusConflict, "storage_conflict")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if receipt.Replayed {
		v.respondImportReplay(w, album, albumID, v2ReplayReceipt{TargetID: receipt.TargetID, ResultCode: receipt.ResultCode})
		return
	}
	row, err := v.store.GetAssetInAlbum(album.OwnerID, albumID, receipt.TargetID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusCreated
	if receipt.ResultCode == "reused" {
		status = http.StatusOK
	}
	writeV2JSON(w, status, v2Envelope{Data: map[string]any{
		"photo_id":   row.PhotoID,
		"version_id": row.VersionID,
		"reused":     receipt.ResultCode == "reused",
	}})
}

type v2ReplayReceipt struct {
	TargetID   string
	ResultCode string
}

func (v *V2Service) respondImportReplay(w http.ResponseWriter, album *v2store.CharacterRow, albumID string, receipt v2ReplayReceipt) {
	row, err := v.store.GetAssetInAlbum(album.OwnerID, albumID, receipt.TargetID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusCreated
	if receipt.ResultCode == "reused" {
		status = http.StatusOK
	}
	w.Header().Set("Idempotency-Replayed", "true")
	writeV2JSON(w, status, v2Envelope{Data: map[string]any{
		"photo_id":   row.PhotoID,
		"version_id": row.VersionID,
		"reused":     receipt.ResultCode == "reused",
	}})
}

// --- R08 · DELETE /v2/albums/{album_id}/photos/{version_id} ------------------------

func (v *V2Service) handleRevokePhotoVersion(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	if id.kind != "admin" {
		writeV2Error(w, http.StatusForbidden, "forbidden")
		return
	}
	key, ok := v2IdempotencyKey(r)
	if !ok {
		writeV2Error(w, http.StatusBadRequest, "invalid_argument")
		return
	}
	albumID := r.PathValue("album_id")
	versionID := r.PathValue("version_id")
	album, err := v.managedAlbumHistory(id, albumID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	ifNoneMatch := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if ifMatch != "" && ifNoneMatch != "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	condition := ifMatch
	fp := v2store.Fingerprint("DELETE", "/v2/albums/"+albumID+"/photos/"+versionID, "", condition)
	principal := id.principalKey()

	// Replay lookup precedes the version precondition check.
	if existing, replayed, lerr := v.store.LookupReceipt(principal, key, fp); lerr != nil {
		if errors.Is(lerr, v2store.ErrKeyConflict) {
			writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		} else {
			writeV2Error(w, http.StatusInternalServerError, "internal_error")
		}
		return
	} else if replayed {
		existing.Replayed = true
		v.respondRevokeReceipt(w, existing)
		return
	}
	if album.DeletedMs.Valid || album.PurgedMs.Valid {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if ifNoneMatch != "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	if ifMatch == "" {
		writeV2Error(w, http.StatusPreconditionRequired, "precondition_required")
		return
	}
	expectedRev, okETag := parseETag(ifMatch)
	if !okETag {
		writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	}
	receipt, err := v.store.RunIdempotent(
		v2store.IdempotentOp{
			PrincipalKey:   principal,
			IdempotencyKey: key,
			Action:         "photo.revoke",
			Fingerprint:    fp,
			Source:         "http",
		},
		func(tx *v2store.WriteTx) (v2store.ExecOutcome, error) {
			now := v2store.NowMs()
			if _, err := v.store.GetActiveCharacter(tx, album.OwnerID, album.CharacterID); err != nil {
				return v2store.ExecOutcome{}, err
			}
			revoked, rerr := v.store.RevokeAssetTx(tx, album.OwnerID, album.CharacterID, albumID, versionID, expectedRev, now)
			if errors.Is(rerr, v2store.ErrAssetRemoved) {
				// R08 distinguishes a stale revision from a second revoke with the current revision.
				row, err := v.store.GetAssetForUpdateTx(tx, album.OwnerID, album.CharacterID, albumID, versionID)
				if err != nil {
					return v2store.ExecOutcome{}, err
				}
				if row.Revision != expectedRev {
					return v2store.ExecOutcome{}, v2store.ErrRevisionConflict
				}
			}
			if rerr != nil {
				return v2store.ExecOutcome{}, rerr
			}
			if err := clearCover(tx, album.OwnerID, versionID, now); err != nil {
				return v2store.ExecOutcome{}, err
			}
			return v2store.ExecOutcome{
				Decision: v2store.DecisionApplied, TargetType: "photo_version",
				TargetID: versionID, ResultCode: "removed",
				Evidence: canonicalJSON(v2RevokeView(revoked, v.mediaRetentionState(revoked))),
			}, nil
		},
	)
	switch {
	case errors.Is(err, v2store.ErrKeyConflict):
		writeV2ErrorFull(w, http.StatusConflict, "key_conflict", false, "", "same key with different request")
		return
	case errors.Is(err, v2store.ErrAssetRemoved):
		writeV2Error(w, http.StatusConflict, "already_removed")
		return
	case errors.Is(err, v2store.ErrRevisionConflict):
		writeV2Error(w, http.StatusPreconditionFailed, "revision_conflict")
		return
	case errors.Is(err, v2store.ErrNotFound):
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	case err != nil:
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	v.respondRevokeReceipt(w, receipt)
}

func (v *V2Service) mediaRetentionState(row *v2store.AssetRow) string {
	if row == nil || !row.StorageRef.Valid || row.StorageRef.String == "" {
		return "not_present"
	}
	path, err := v.resolveStoredAsset(row)
	if err != nil {
		return "retained"
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "deleted"
	}
	return "retained"
}

func v2RevokeView(row *v2store.AssetRow, mediaState string) map[string]any {
	retention := map[string]any{
		"record": "minimum_history",
		"media":  mediaState,
	}
	return map[string]any{
		"photo_id":   row.PhotoID,
		"version_id": row.VersionID,
		"removed":    true,
		"removed_at": msToRFC3339(row.RemovedMs.Int64),
		"retention":  retention,
	}
}

func (v *V2Service) respondRevokeReceipt(w http.ResponseWriter, receipt v2store.Receipt) {
	var data map[string]any
	if json.Unmarshal([]byte(receipt.Evidence), &data) != nil || data["removed"] != true {
		writeV2Error(w, 500, "internal_error")
		return
	}
	if receipt.Replayed {
		w.Header().Set("Idempotency-Replayed", "true")
		if _, ok := data["removed_at"]; !ok {
			data["version_id"] = receipt.TargetID
			data["removed_at"] = nil
			data["replayed"] = true
		}
	}
	writeV2JSON(w, 200, v2Envelope{Data: data})
}

// verifyOriginalReadable checks that a current/archived version still has a
// readable, integrity-matching original file. It is strictly read-only and is
// used by R09 recall so damaged or missing bytes never claim originality.
func (v *V2Service) verifyOriginalReadable(row *v2store.AssetRow) bool {
	if row == nil || (row.Availability != "current" && row.Availability != "archived") {
		return false
	}
	return v.originalReadable(row)
}

// originalPresent performs a lightweight file existence and readability check
// for list views such as GET /v2/recycle-bin without reading or decoding the
// full image payload. Full SHA-256 and decode verification remains enforced on
// restore via originalReadable.
func (v *V2Service) originalPresent(row *v2store.AssetRow) bool {
	path, err := v.resolveStoredAsset(row)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func (v *V2Service) originalReadable(row *v2store.AssetRow) bool {
	path, err := v.resolveStoredAsset(row)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != row.Sha256 {
		return false
	}
	info, err := media.ValidateImageBytes(data, "", false)
	if err != nil {
		return false
	}
	// media_type records whether the stored original is an animated GIF.
	if row.MediaType == "gif" && !(info.Format == "gif" && info.Animated) {
		return false
	}
	if row.MediaType == "image" && info.Format == "gif" && info.Animated {
		return false
	}
	return true
}

// --- R17 · GET /v2/albums/{album_id}/photos/{version_id}/media ---------------------

func (v *V2Service) handleAdminPreviewMedia(w http.ResponseWriter, r *http.Request) {
	id := v.lifecycleAdmin(w, r)
	if id == nil {
		return
	}
	albumID := r.PathValue("album_id")
	versionID := r.PathValue("version_id")
	query, err := url.ParseQuery(r.URL.RawQuery)
	values, present := query["include_removed"]
	if err != nil || len(query) > 1 || (len(query) > 0 && !present) || (present && (len(values) != 1 || (values[0] != "0" && values[0] != "1"))) {
		writeV2Error(w, 422, "invalid_argument")
		return
	}
	includeRemoved := query.Get("include_removed") == "1"
	album, err := v.managedAlbumHistory(id, albumID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, 404, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, 500, "internal_error")
		return
	}
	// Recycle-bin previews are scoped to the current space, just like R20.
	if (includeRemoved && album.OwnerID != id.ownerID) || album.PurgedMs.Valid || (album.DeletedMs.Valid && !includeRemoved) {
		writeV2Error(w, 404, "not_found")
		return
	}
	row, err := v.store.GetAssetInAlbum(album.OwnerID, albumID, versionID)
	if errors.Is(err, v2store.ErrNotFound) {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if row.CharacterID != album.CharacterID {
		writeV2Error(w, http.StatusNotFound, "not_found")
		return
	}
	if album.DeletedMs.Valid && row.Availability != "removed" {
		writeV2Error(w, 404, "not_found")
		return
	}
	if row.PurgedMs.Valid || (row.Availability != "current" && row.Availability != "archived" && !(includeRemoved && row.Availability == "removed")) {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	path, err := v.resolveStoredAsset(row)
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
	if hex.EncodeToString(sum[:]) != row.Sha256 {
		writeV2Error(w, http.StatusGone, "media_missing")
		return
	}
	info, err := media.ValidateImageBytes(data, "", false)
	if err != nil {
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
	w.Header().Set("X-Content-SHA256", row.Sha256)
	w.Header().Set("Digest", "sha-256="+digest)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
