package manage

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxCharacterPackPages = 1000
	characterPackPageSize = 10
)

var (
	coverExcludedSummaryRe = regexp.MustCompile(`(?i)(?:第一人称|空镜|无人|空房间|空沙发|空桌|被子|枕头|风景|窗外|桌面静物|餐具|食物|杯子特写|\bpov\b|first[_\s-]?person|empty\s+room|no\s+person|quilt|blanket)`)
	coverPortraitSummaryRe = regexp.MustCompile(`(?i)(?:自拍|对镜|女孩|少女|女生|男孩|少年|角色|人物|出镜|半身|全身|肖像|正脸|侧脸|微笑|看向镜头|试穿|穿搭|人像|\bselfie\b|\bportrait\b|\bmirror\b|\bgirl\b|\bboy\b|\bcharacter\b|\bperson\b|\btry[_\s-]?on\b|\boutfit\b)`)
)

type r09ProjectionResp struct {
	Data *struct {
		Projection        string              `json:"projection"`
		Items             []r09ProjectionItem `json:"items"`
		NextCursor        string              `json:"next_cursor"`
		InventoryRevision string              `json:"inventory_revision"`
	} `json:"data"`
	Error *manageErrorDetail `json:"error"`
}

type r09ProjectionItem struct {
	PhotoID       string   `json:"photo_id"`
	VersionID     string   `json:"version_id"`
	Revision      int64    `json:"revision"`
	Purpose       string   `json:"purpose"`
	ReferenceKind string   `json:"reference_kind,omitempty"`
	Sha256        string   `json:"sha256"`
	Availability  string   `json:"availability"`
	VisualSummary string   `json:"visual_summary"`
	MediaType     string   `json:"media_type"`
	OutfitID      *string  `json:"outfit_id"`
	SceneID       *string  `json:"scene_id"`
	CameraID      *string  `json:"camera_id"`
	SceneTag      *string  `json:"scene_tag"`
	Room          *string  `json:"room"`
	TimeSlot      *string  `json:"time_slot"`
	View          *string  `json:"view"`
	Tags          []string `json:"tags"`
}

type packManifest struct {
	SchemaVersion int           `json:"schema_version"`
	Profile       string        `json:"profile"`
	Character     packCharacter `json:"character"`
	Cover         string        `json:"cover"`
	Photos        []packPhoto   `json:"photos"`
	References    []any         `json:"references"`
}

type packCharacter struct {
	DisplayName string `json:"display_name"`
}

type packPhoto struct {
	File          string   `json:"file"`
	Sha256        string   `json:"sha256"`
	Purpose       string   `json:"purpose"`
	ReferenceKind string   `json:"reference_kind,omitempty"`
	VisualSummary string   `json:"visual_summary"`
	MediaType     string   `json:"media_type"`
	OutfitID      string   `json:"outfit_id,omitempty"`
	SceneID       string   `json:"scene_id,omitempty"`
	CameraID      string   `json:"camera_id,omitempty"`
	SceneTag      string   `json:"scene_tag,omitempty"`
	Room          string   `json:"room,omitempty"`
	TimeSlot      string   `json:"time_slot,omitempty"`
	View          string   `json:"view,omitempty"`
	Tags          []string `json:"tags,omitempty"`
}

type exportError struct {
	status int
	code   string
	field  string
	reason string
}

func (e *exportError) Error() string { return e.code }

func (s *Server) handleExportCharacterPackAPI(w http.ResponseWriter, r *http.Request, albumID string) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	auth, ok := s.authFromRequest(r)
	if !ok {
		sendCoreStyleError(w, http.StatusUnauthorized, "manage_session_required", false, "", "")
		return
	}
	displayName := ""
	var revision float64
	var cover string
	found := false
	for _, ch := range auth.core.chars {
		aid, _ := ch["album_id"].(string)
		if aid == albumID {
			revision, _ = ch["revision"].(float64)
			cover, _ = ch["cover_version_id"].(string)
			found = true
			displayName, _ = ch["display_name"].(string)
			break
		}
	}
	if !found {
		sendCoreStyleError(w, http.StatusNotFound, "not_found", false, "", "")
		return
	}

	// Validate profile query parameter.
	q := r.URL.Query()
	if vals, exists := q["profile"]; exists {
		if len(vals) != 1 {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "profile", "duplicate profile parameter")
			return
		}
		p := vals[0]
		if p == "" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "profile", "profile cannot be empty")
			return
		}
		if p == "full" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "unsupported_profile", false, "profile", "full profile is not supported in V1.2")
			return
		}
		if p != "standard" {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "profile", "unsupported profile value")
			return
		}
	}

	zipBytes, err := s.buildCharacterPackZIP(r.Context(), albumID, displayName, cover, revision)
	if err != nil {
		var ee *exportError
		if errors.As(err, &ee) {
			sendCoreStyleError(w, ee.status, ee.code, false, ee.field, ee.reason)
			return
		}
		sendCoreStyleError(w, http.StatusBadGateway, "core_management_unavailable", true, "", "failed to export character pack")
		return
	}

	asciiName, utf8Name := safePackDownloadFilename(displayName)
	noStore(w)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiName, utf8Name))
	w.Header().Set("Content-Length", strconv.Itoa(len(zipBytes)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

func (s *Server) buildCharacterPackZIP(ctx context.Context, albumID, displayName, cover string, revision float64) ([]byte, error) {
	items, invRev, invErr := s.fetchPackInventory(ctx, albumID)
	if invErr != nil {
		return nil, invErr
	}
	var allCurrent []r09ProjectionItem
	for _, it := range items {
		if it.Availability == "current" {
			allCurrent = append(allCurrent, it)
		}
	}
	if len(allCurrent) == 0 {
		return nil, &exportError{status: http.StatusConflict, code: "empty_pack", reason: "album has no active photos to export"}
	}

	// Stable 1:1 pack-local opaque code mappers per ID category.
	outfitMap := make(map[string]string)
	sceneMap := make(map[string]string)
	cameraMap := make(map[string]string)
	mapID := func(m map[string]string, prefix, raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		if code, ok := m[raw]; ok {
			return code
		}
		code := fmt.Sprintf("%s_%03d", prefix, len(m)+1)
		m[raw] = code
		return code
	}

	type preparedPhoto struct {
		item  r09ProjectionItem
		file  string
		clean []byte
		entry packPhoto
	}

	prepared := make([]preparedPhoto, 0, len(allCurrent))
	seq := make(map[string]int)
	coreAlbum, _ := escapedID(albumID)

	for _, it := range allCurrent {
		if it.Purpose == "try_on" && (it.OutfitID == nil || strings.TrimSpace(*it.OutfitID) == "") {
			return nil, &exportError{status: http.StatusUnprocessableEntity, code: "unsafe_media", reason: "try_on photo missing outfit_id"}
		}

		coreVersion, ok := escapedID(it.VersionID)
		if !ok {
			return nil, &exportError{status: http.StatusConflict, code: "album_changed", reason: "invalid photo version"}
		}
		status, _, rawMedia, callErr := s.callCoreCtx(ctx, http.MethodGet, "/v2/albums/"+coreAlbum+"/photos/"+coreVersion+"/media", nil, nil, 0)
		if callErr != nil {
			return nil, callErr
		}
		if status == http.StatusNotFound || status == http.StatusGone || status == http.StatusConflict {
			return nil, &exportError{status: http.StatusConflict, code: "album_changed", reason: "photo changed during export"}
		}
		if status != http.StatusOK {
			return nil, &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "failed to read photo media"}
		}
		if sha256Hex(rawMedia) != strings.ToLower(it.Sha256) {
			return nil, &exportError{status: http.StatusConflict, code: "album_changed", reason: "photo digest mismatch during export"}
		}

		stripped, stripDetail, stripErr := stripImageMetadataWithDetail(rawMedia)
		if stripErr != nil {
			if s.logger != nil {
				s.logger.Warn("manage character pack export rejected unsafe media",
					"photo_id", it.PhotoID,
					"version_id", it.VersionID,
					"reason", stripDetail,
				)
			}
			return nil, &exportError{status: http.StatusUnprocessableEntity, code: "unsafe_media", reason: "media failed lossless privacy stripping"}
		}
		cleanSHA := sha256Hex(stripped.Data)

		seq[it.Purpose]++
		relFile := fmt.Sprintf("photos/%s_%03d%s", it.Purpose, seq[it.Purpose], stripped.Ext)
		p := packPhoto{
			File:          relFile,
			Sha256:        cleanSHA,
			Purpose:       it.Purpose,
			ReferenceKind: it.ReferenceKind,
			VisualSummary: it.VisualSummary,
			MediaType:     stripped.MediaType,
		}
		if it.OutfitID != nil {
			p.OutfitID = mapID(outfitMap, "outfit", *it.OutfitID)
		}
		if it.SceneID != nil {
			p.SceneID = mapID(sceneMap, "scene", *it.SceneID)
		}
		if it.CameraID != nil {
			p.CameraID = mapID(cameraMap, "camera", *it.CameraID)
		}
		if it.SceneTag != nil {
			p.SceneTag = strings.TrimSpace(*it.SceneTag)
		}
		if it.Room != nil {
			p.Room = strings.TrimSpace(*it.Room)
		}
		if it.TimeSlot != nil {
			p.TimeSlot = strings.TrimSpace(*it.TimeSlot)
		}
		if it.View != nil {
			p.View = strings.TrimSpace(*it.View)
		}
		if len(it.Tags) > 0 {
			tags := make([]string, 0, len(it.Tags))
			for _, t := range it.Tags {
				if ts := strings.TrimSpace(t); ts != "" {
					tags = append(tags, ts)
				}
			}
			if len(tags) > 0 {
				p.Tags = tags
			}
		}

		prepared = append(prepared, preparedPhoto{
			item:  it,
			file:  relFile,
			clean: stripped.Data,
			entry: p,
		})
	}

	// Pick cover server-side across the full album.
	candidates := make([]coverCandidate, 0, len(prepared))
	for _, pp := range prepared {
		candidates = append(candidates, coverCandidate{
			file:      pp.file,
			purpose:   pp.item.Purpose,
			versionID: pp.item.VersionID,
			view:      derefString(pp.item.View),
			sceneTag:  derefString(pp.item.SceneTag),
			tags:      pp.item.Tags,
			summary:   pp.item.VisualSummary,
		})
	}
	coverFile := pickPackCover(candidates, cover)

	photos := make([]packPhoto, 0, len(prepared))
	for _, pp := range prepared {
		photos = append(photos, pp.entry)
	}
	manifest := packManifest{
		SchemaVersion: 1,
		Profile:       "standard",
		Character:     packCharacter{DisplayName: displayName},
		Cover:         coverFile,
		Photos:        photos,
		References:    []any{},
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to encode manifest"}
	}

	// Pack into ZIP (manifest.json + photos/*, no references/ directory).
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	mw, err := zw.Create("manifest.json")
	if err != nil {
		return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to write manifest"}
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to write manifest"}
	}
	for _, pp := range prepared {
		pw, err := zw.Create(pp.file)
		if err != nil {
			return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to write photo"}
		}
		if _, err := pw.Write(pp.clean); err != nil {
			return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to write photo"}
		}
	}
	if err := zw.Close(); err != nil {
		return nil, &exportError{status: http.StatusInternalServerError, code: "internal_error", reason: "failed to finalize zip"}
	}

	// Re-verify inventory_revision right before sending response.
	recheckRev, err := s.fetchCurrentInventoryRevision(ctx, albumID)
	if err != nil {
		return nil, err
	}
	chars, _, reject, err := s.fetchCoreMe(ctx)
	if err != nil || reject != "" {
		return nil, errors.New("profile verification failed")
	}
	unchanged := false
	for _, ch := range chars {
		if ch["album_id"] == albumID && revision > 0 && ch["revision"] == revision {
			unchanged = true
			break
		}
	}
	if !unchanged || recheckRev != invRev {
		return nil, &exportError{status: http.StatusConflict, code: "album_changed", reason: "album inventory or profile changed before download"}
	}

	return zipBuf.Bytes(), nil
}

type coverCandidate struct {
	file      string
	purpose   string
	versionID string
	view      string
	sceneTag  string
	tags      []string
	summary   string
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func classifyPackCoverCandidate(c coverCandidate) string {
	view := strings.ToLower(strings.TrimSpace(c.view))
	scene := strings.ToLower(strings.TrimSpace(c.sceneTag))

	if view == "pov" || view == "first_person" || view == "first-person" ||
		strings.Contains(scene, "empty") || strings.Contains(scene, "空镜") ||
		coverExcludedSummaryRe.MatchString(c.summary) {
		return "excluded"
	}
	for _, rawTag := range c.tags {
		t := strings.ToLower(strings.TrimSpace(rawTag))
		if t == "pov" || t == "first_person" || t == "first-person" || t == "empty" || t == "空镜" {
			return "excluded"
		}
	}

	if view == "selfie" || view == "mirror" || coverPortraitSummaryRe.MatchString(c.summary) {
		return "portrait"
	}
	for _, rawTag := range c.tags {
		t := strings.ToLower(strings.TrimSpace(rawTag))
		if t == "selfie" || t == "mirror" || t == "portrait" || t == "自拍" || t == "对镜" || t == "人像" {
			return "portrait"
		}
	}
	return "unknown"
}

// pickPackCover prefers the exported custom version, then ranks the
// entire album: try_on portrait -> try_on unknown -> daily portrait -> daily
// unknown -> fallback first daily -> fallback first try_on (ties by version_id ASC).
func pickPackCover(candidates []coverCandidate, cover string) string {
	for _, c := range candidates {
		if cover != "" && c.versionID == cover {
			return c.file
		}
	}
	pickFirst := func(match func(coverCandidate) bool) (string, bool) {
		bestFile := ""
		bestVID := ""
		for _, c := range candidates {
			if !match(c) {
				continue
			}
			if bestFile == "" || c.versionID < bestVID {
				bestFile = c.file
				bestVID = c.versionID
			}
		}
		return bestFile, bestFile != ""
	}

	if f, ok := pickFirst(func(c coverCandidate) bool {
		return c.purpose == "try_on" && classifyPackCoverCandidate(c) == "portrait"
	}); ok {
		return f
	}
	if f, ok := pickFirst(func(c coverCandidate) bool {
		return c.purpose == "try_on" && classifyPackCoverCandidate(c) == "unknown"
	}); ok {
		return f
	}
	if f, ok := pickFirst(func(c coverCandidate) bool {
		return c.purpose == "daily" && classifyPackCoverCandidate(c) == "portrait"
	}); ok {
		return f
	}
	if f, ok := pickFirst(func(c coverCandidate) bool { return c.purpose == "daily" && classifyPackCoverCandidate(c) == "unknown" }); ok {
		return f
	}
	if f, ok := pickFirst(func(c coverCandidate) bool { return c.purpose == "daily" }); ok {
		return f
	}
	if f, ok := pickFirst(func(c coverCandidate) bool { return c.purpose == "try_on" }); ok {
		return f
	}
	f, _ := pickFirst(func(c coverCandidate) bool { return c.purpose == "reference" })
	return f
}

func (s *Server) fetchCurrentInventoryRevision(ctx context.Context, albumID string) (string, error) {
	coreAlbum, _ := escapedID(albumID)
	reqBody, _ := json.Marshal(map[string]any{
		"projection": "character_pack",
		"purpose":    "daily",
		"limit":      1,
	})
	status, _, raw, err := s.callCoreCtx(ctx, http.MethodPost, "/v2/albums/"+coreAlbum+"/photos/search", reqBody, map[string]string{
		"Content-Type": "application/json",
	}, 0)
	if err != nil {
		return "", err
	}
	var resp r09ProjectionResp
	if json.Unmarshal(raw, &resp) != nil {
		return "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "invalid projection response"}
	}
	if status == http.StatusConflict && resp.Error != nil && resp.Error.Code == "album_changed" {
		return "", &exportError{status: http.StatusConflict, code: "album_changed", reason: "album inventory changed"}
	}
	if status != http.StatusOK || resp.Data == nil {
		return "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "failed to verify album inventory"}
	}
	return resp.Data.InventoryRevision, nil
}

// Use the same strict, revision-pinned inventory for export, preview and append.
func (s *Server) fetchPackInventory(ctx context.Context, albumID string) ([]r09ProjectionItem, string, *exportError) {
	var items []r09ProjectionItem
	var revision string
	for _, purpose := range []string{"daily", "try_on", "reference"} {
		rows, rev, err := s.fetchPreviewProjectionItems(ctx, albumID, purpose, revision)
		if err != nil {
			var ee *exportError
			if errors.As(err, &ee) {
				return nil, "", ee
			}
			return nil, "", &exportError{status: http.StatusBadGateway, code: "core_management_unavailable", reason: "failed to read album inventory"}
		}
		items = append(items, rows...)
		revision = rev
	}
	return items, revision, nil
}

func safePackDownloadFilename(displayName string) (asciiName string, utf8Encoded string) {
	cleaned := strings.TrimSpace(displayName)
	if cleaned == "" {
		cleaned = "character"
	}
	var utf8Buf strings.Builder
	var asciiBuf strings.Builder
	for _, r := range cleaned {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 0x20:
			continue
		default:
			utf8Buf.WriteRune(r)
			if r >= 0x20 && r <= 0x7E && r != ';' {
				asciiBuf.WriteRune(r)
			}
		}
	}
	utf8Base := strings.TrimSpace(utf8Buf.String())
	if utf8Base == "" {
		utf8Base = "character"
	}
	asciiBase := strings.TrimSpace(asciiBuf.String())
	if asciiBase == "" {
		asciiBase = "character-pack"
	} else {
		asciiBase = asciiBase + "-pack"
	}
	return asciiBase + ".zip", url.PathEscape(utf8Base + "-pack.zip")
}
