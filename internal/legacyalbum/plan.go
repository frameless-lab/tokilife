// Package legacyalbum implements the V1.2 U1 legacy album upgrade workflow.
//
// It builds a read-only plan from the original manifest, then uses only the
// existing Core management API (R01-R07) and admin read routes (R09/R17) to
// create the target character/album and import each original file as its own
// photo version. It never writes SQLite directly and never modifies originals.
package legacyalbum

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	PurposeDaily = "daily"
	PurposeTryOn = "try_on"

	StatusReady    = "ready"
	StatusPending  = "pending"
	StatusExcluded = "excluded"
	StatusRejected = "rejected"
	StatusConflict = "conflict"

	maxPhotoBytes      = 20 << 20
	maxManifestSummary = 2000
)

// ItemPlan is the per-entry decision for one legacy manifest entry.
type ItemPlan struct {
	ItemID          string   `json:"item_id"`
	RelPath         string   `json:"rel_path"`
	Purpose         string   `json:"purpose"`
	Status          string   `json:"status"`
	Reason          string   `json:"reason,omitempty"`
	SHA256          string   `json:"sha256,omitempty"`
	Size            int64    `json:"size,omitempty"`
	VisualSummary   string   `json:"visual_summary,omitempty"`
	OutfitID        string   `json:"outfit_id,omitempty"`
	SceneTag        string   `json:"scene_tag,omitempty"`
	Room            string   `json:"room,omitempty"`
	TimeSlot        string   `json:"time_slot,omitempty"`
	View            string   `json:"view,omitempty"`
	MediaType       string   `json:"media_type,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	SourceRef       string   `json:"source_ref,omitempty"`
	IdempotencyKey  string   `json:"idempotency_key,omitempty"`
	ContentType     string   `json:"-"`
	AbsPath         string   `json:"-"`
	ValidationError string   `json:"validation_error,omitempty"`
}

// CharacterPlan summarises one legacy source character.
type CharacterPlan struct {
	SourceCharacter  string     `json:"source_character"`
	DisplayName      string     `json:"display_name"`
	AssetsDir        string     `json:"assets_dir"`
	ManifestPath     string     `json:"manifest_path"`
	ManifestSHA256   string     `json:"manifest_sha256"`
	ManifestReadable bool       `json:"manifest_readable"`
	ManifestValid    bool       `json:"manifest_valid"`
	ManifestEmpty    bool       `json:"manifest_empty,omitempty"`
	EntryCount       int        `json:"entry_count"`
	DailyReady       int        `json:"daily_ready"`
	TryOnReady       int        `json:"try_on_ready"`
	Pending          int        `json:"pending"`
	Excluded         int        `json:"excluded"`
	Rejected         int        `json:"rejected"`
	Conflict         int        `json:"conflict"`
	Unregistered     []string   `json:"unregistered,omitempty"`
	Risks            []string   `json:"risks,omitempty"`
	Items            []ItemPlan `json:"items"`
}

// HasImportableWork reports whether a parsed manifest can ever import or
// become importable after fixing pending entries. An excluded-only manifest
// has nothing to migrate.
func (p *CharacterPlan) HasImportableWork() bool {
	return len(p.ReadyItems()) > 0 || p.Pending > 0
}

// ReadyItems returns the importable items in manifest order.
func (p *CharacterPlan) ReadyItems() []ItemPlan {
	out := make([]ItemPlan, 0, p.DailyReady+p.TryOnReady)
	for _, it := range p.Items {
		if it.Status == StatusReady {
			out = append(out, it)
		}
	}
	return out
}

// Finalize recomputes the per-status counters from Items.
func (p *CharacterPlan) Finalize() {
	p.DailyReady, p.TryOnReady, p.Pending, p.Excluded, p.Rejected, p.Conflict = 0, 0, 0, 0, 0, 0
	for _, it := range p.Items {
		switch it.Status {
		case StatusReady:
			if it.Purpose == PurposeTryOn {
				p.TryOnReady++
			} else {
				p.DailyReady++
			}
		case StatusPending:
			p.Pending++
		case StatusExcluded:
			p.Excluded++
		case StatusRejected:
			p.Rejected++
		case StatusConflict:
			p.Conflict++
		}
	}
}

// validatePlanExecutable rejects unreadable, structurally invalid or entry-less
// manifests so preview, apply and verify agree on what can run.
func validatePlanExecutable(plan *CharacterPlan) error {
	if !plan.ManifestReadable {
		return errors.New("旧清单不可读，未写入任何数据")
	}
	if !plan.ManifestValid {
		if detail := manifestInvalidDetail(plan.Risks); detail != "" {
			return errors.New("旧清单损坏或结构非法，未写入任何数据: " + detail)
		}
		return errors.New("旧清单损坏或结构非法，未写入任何数据")
	}
	if plan.EntryCount == 0 {
		return errors.New("旧清单没有任何旧条目，无需迁移，未写入任何数据")
	}
	if !plan.HasImportableWork() {
		return errors.New("旧清单没有可导入条目（全部被排除），无需迁移，未写入任何数据")
	}
	return nil
}

func manifestInvalidDetail(risks []string) string {
	for _, r := range risks {
		if strings.HasPrefix(r, "manifest_invalid: ") {
			return strings.TrimPrefix(r, "manifest_invalid: ")
		}
	}
	return ""
}

// validateManifestEntryLists checks the raw JSON structure of items and
// try_on_items before decoding. A null element (or any other non-object
// element) must invalidate the whole manifest instead of silently becoming an
// empty ManifestEntry. A whole optional list set to null keeps its legacy
// meaning (no entries).
func validateManifestEntryLists(top map[string]json.RawMessage) error {
	for _, container := range []string{"items", "try_on_items"} {
		rawList, ok := top[container]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(rawList)
		if bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var elems []json.RawMessage
		if err := json.Unmarshal(trimmed, &elems); err != nil {
			return fmt.Errorf("%s must be an array of objects", container)
		}
		for i, elem := range elems {
			et := bytes.TrimSpace(elem)
			var obj map[string]json.RawMessage
			if len(et) == 0 || et[0] != '{' || json.Unmarshal(et, &obj) != nil || obj == nil {
				return fmt.Errorf("%s[%d] must be a JSON object, got %s", container, i, rawJSONKind(et))
			}
		}
	}
	return nil
}

func rawJSONKind(raw []byte) string {
	if len(raw) == 0 {
		return "empty value"
	}
	switch raw[0] {
	case 'n':
		return "null"
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return "number"
	}
	return "invalid value"
}

func normalizeRetiredPath(p string) string {
	return strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
}

func manifestPathFor(cfg *config.ServiceConfig, characterID string) (string, string) {
	cs := cfg.Characters[characterID]
	if strings.TrimSpace(cs.ManifestPath) != "" {
		return cs.AssetsDir, cs.ManifestPath
	}
	primary := filepath.Join(cs.AssetsDir, "manifest.json")
	if info, err := os.Stat(primary); err == nil && !info.IsDir() {
		return cs.AssetsDir, primary
	}
	legacy := filepath.Join(cs.AssetsDir, "album_manifest.json")
	if info, err := os.Stat(legacy); err == nil && !info.IsDir() {
		return cs.AssetsDir, legacy
	}
	return cs.AssetsDir, primary
}

func defaultDisplayNameFor(characterID string) string {
	if strings.TrimSpace(characterID) == config.DefaultCharacterID {
		return config.DefaultCharacterName
	}
	return characterID
}

// BuildCharacterPlan reads the legacy manifest and validates every entry
// without writing anything.
func BuildCharacterPlan(cfg *config.ServiceConfig, characterID string) *CharacterPlan {
	assetsDir, manifestPath := manifestPathFor(cfg, characterID)
	plan := &CharacterPlan{
		SourceCharacter: characterID,
		DisplayName:     defaultDisplayNameFor(characterID),
		AssetsDir:       assetsDir,
		ManifestPath:    manifestPath,
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		plan.Risks = append(plan.Risks, "manifest_unreadable: "+err.Error())
		return plan
	}
	plan.ManifestReadable = true
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	sum := sha256.Sum256(raw)
	plan.ManifestSHA256 = hex.EncodeToString(sum[:])

	// Structural validity is checked separately from readability and from the
	// file digest: a digest alone does not prove the manifest is usable.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		plan.Risks = append(plan.Risks, "manifest_invalid: top-level value must be a JSON object")
		return plan
	}
	if err := validateManifestEntryLists(top); err != nil {
		plan.Risks = append(plan.Risks, "manifest_invalid: "+err.Error())
		return plan
	}
	var mf assets.ManifestFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		plan.Risks = append(plan.Risks, "manifest_invalid: "+err.Error())
		return plan
	}
	plan.ManifestValid = true
	plan.EntryCount = len(mf.Items) + len(mf.TryOnItems)
	if plan.EntryCount == 0 {
		plan.ManifestEmpty = true
		plan.Risks = append(plan.Risks, "manifest_empty: no legacy entries; nothing to migrate")
		plan.Finalize()
		return plan
	}

	// Legacy retired paths (excluded_paths) are compared using the same
	// assets-root-relative POSIX representation as imported rel_path values.
	retiredPaths := make(map[string]struct{}, len(mf.ExcludedPaths))
	for _, p := range mf.ExcludedPaths {
		if norm := normalizeRetiredPath(p); norm != "" {
			retiredPaths[norm] = struct{}{}
		}
	}

	type rawEntry struct {
		entry   assets.ManifestEntry
		purpose string // container purpose: daily for items, try_on for try_on_items
	}
	entries := make([]rawEntry, 0, len(mf.Items)+len(mf.TryOnItems))
	for _, e := range mf.Items {
		entries = append(entries, rawEntry{entry: e, purpose: PurposeDaily})
	}
	for _, e := range mf.TryOnItems {
		entries = append(entries, rawEntry{entry: e, purpose: PurposeTryOn})
	}

	idCounts := make(map[string]int)
	for _, re := range entries {
		id := strings.TrimSpace(re.entry.ID)
		if id != "" {
			idCounts[id]++
		}
	}
	referenced := make(map[string]struct{})
	items := make([]ItemPlan, 0, len(entries))
	for _, re := range entries {
		item := planEntry(assetsDir, characterID, re.purpose, re.entry, retiredPaths)
		if item.ItemID != "" && idCounts[item.ItemID] > 1 &&
			(item.Status == StatusReady || item.Status == StatusPending) {
			item.Status = StatusConflict
			item.Reason = "duplicate_source_id"
		}
		if rel := item.RelPath; rel != "" {
			referenced[rel] = struct{}{}
		}
		items = append(items, item)
	}
	// Duplicated raw items are never silently imported, even when one copy is valid.
	plan.Items = items
	plan.Unregistered = findUnregisteredFiles(assetsDir, referenced)
	if len(plan.Unregistered) > 0 {
		plan.Risks = append(plan.Risks, fmt.Sprintf("unregistered_files=%d", len(plan.Unregistered)))
	}
	plan.Finalize()
	for _, it := range plan.Items {
		switch {
		case it.Status == StatusConflict && it.Reason == "duplicate_source_id":
			plan.Risks = append(plan.Risks, "duplicate_source_id:"+it.ItemID)
		case it.Status == StatusExcluded && it.Reason == "other_character":
			plan.Risks = append(plan.Risks, "other_character_item:"+it.ItemID)
		case it.Status == StatusExcluded && it.Reason == "reference_item":
			plan.Risks = append(plan.Risks, "reference_item:"+it.ItemID)
		case it.Status == StatusExcluded && it.Reason == "disabled_item":
			plan.Risks = append(plan.Risks, "disabled_item:"+it.ItemID)
		case it.Status == StatusExcluded && it.Reason == "generated_source":
			plan.Risks = append(plan.Risks, "generated_source:"+it.ItemID)
		case it.Status == StatusExcluded && it.Reason == "retired_path":
			label := it.ItemID
			if label == "" {
				label = it.RelPath
			}
			plan.Risks = append(plan.Risks, "retired_path:"+label)
		case it.Status == StatusRejected:
			plan.Risks = append(plan.Risks, "rejected:"+it.ItemID+":"+it.Reason)
		}
	}
	return plan
}

func planEntry(assetsDir, sourceChar, containerPurpose string, e assets.ManifestEntry, retiredPaths map[string]struct{}) ItemPlan {
	item := ItemPlan{
		ItemID:  strings.TrimSpace(e.ID),
		RelPath: strings.ReplaceAll(strings.TrimSpace(e.RelPath), "\\", "/"),
		Purpose: containerPurpose,
	}
	if item.RelPath == "" {
		if f := extraString(e.Extra, "file"); f != "" {
			item.RelPath = strings.ReplaceAll(strings.TrimSpace(f), "\\", "/")
		}
	}
	// Retired paths (legacy excluded_paths) never enter the album, regardless
	// of other metadata, for both items and try_on_items.
	if item.RelPath != "" {
		if _, retired := retiredPaths[item.RelPath]; retired {
			item.Status, item.Reason = StatusExcluded, "retired_path"
			return item
		}
	}

	// Explicit purpose/mode markers. Absent values fall back to the container
	// (compatible with v1.1.0 manifests); contradictory or unknown values are
	// left for confirmation instead of defaulting to daily.
	var markers []string
	if rawPurpose, ok := e.Extra["purpose"]; ok {
		var pv any
		if err := json.Unmarshal(rawPurpose, &pv); err != nil {
			pv = nil
		}
		ps, isStr := pv.(string)
		ps = strings.ToLower(strings.TrimSpace(ps))
		if !isStr || ps == "" {
			item.Status, item.Reason = StatusPending, "ambiguous_purpose"
			return item
		}
		if ps != PurposeDaily && ps != PurposeTryOn && ps != "reference" {
			item.Status, item.Reason = StatusPending, "ambiguous_purpose"
			return item
		}
		markers = append(markers, ps)
	}
	if mode := strings.ToLower(strings.TrimSpace(e.Mode)); mode != "" {
		if mode != PurposeDaily && mode != PurposeTryOn && mode != "reference" {
			item.Status, item.Reason = StatusPending, "ambiguous_mode"
			return item
		}
		markers = append(markers, mode)
	}
	for i := 1; i < len(markers); i++ {
		if markers[i] != markers[0] {
			item.Status, item.Reason = StatusPending, "purpose_conflict"
			return item
		}
	}
	explicit := ""
	if len(markers) > 0 {
		explicit = markers[0]
	}
	if explicit == "reference" {
		item.Status, item.Reason = StatusExcluded, "reference_item"
		return item
	}
	if explicit == PurposeDaily && containerPurpose == PurposeTryOn {
		item.Status, item.Reason = StatusPending, "purpose_conflict"
		return item
	}
	switch explicit {
	case PurposeTryOn:
		item.Purpose = PurposeTryOn
	case PurposeDaily:
		item.Purpose = PurposeDaily
	}

	// Enabled marker: absent means enabled (v1.1.0 default); only an explicit
	// boolean false is a disabled item.
	if rawEnabled, ok := e.Extra["enabled"]; ok {
		var ev any
		if err := json.Unmarshal(rawEnabled, &ev); err != nil {
			ev = nil
		}
		enabled, isBool := ev.(bool)
		if !isBool {
			item.Status, item.Reason = StatusPending, "ambiguous_enabled"
			return item
		}
		if !enabled {
			item.Status, item.Reason = StatusExcluded, "disabled_item"
			return item
		}
	}
	if item.ItemID == "" {
		item.Status, item.Reason = StatusPending, "missing_item_id"
		return item
	}
	if len(item.ItemID) > 128 || strings.ContainsAny(item.ItemID, "\x00\r\n") {
		item.Status, item.Reason = StatusPending, "invalid_item_id"
		return item
	}
	item.IdempotencyKey = stableKey("photo", sourceChar, item.ItemID)
	item.SourceRef = sourceRefFor(sourceChar, item.ItemID)
	if e.CharacterID != "" && strings.TrimSpace(e.CharacterID) != sourceChar {
		item.Status, item.Reason = StatusExcluded, "other_character"
		return item
	}
	if extraBool(e.Extra, "disabled") {
		item.Status, item.Reason = StatusExcluded, "disabled_item"
		return item
	}
	if extraBool(e.Extra, "is_reference") || extraBool(e.Extra, "reference") {
		item.Status, item.Reason = StatusExcluded, "reference_item"
		return item
	}
	switch extraString(e.Extra, "status") {
	case "disabled", "inactive", "archived", "deprecated":
		item.Status, item.Reason = StatusExcluded, "disabled_item"
		return item
	}
	if extraString(e.Extra, "reference_kind") != "" || extraString(e.Extra, "scene_id") != "" || extraString(e.Extra, "camera_id") != "" {
		item.Status, item.Reason = StatusExcluded, "reference_item"
		return item
	}
	if src := strings.TrimSpace(e.Source); src == "studio" || src == "dsh-image-gen" {
		item.Status, item.Reason = StatusExcluded, "generated_source"
		return item
	}
	if strings.TrimSpace(e.OwnerID) != "" {
		item.Status, item.Reason = StatusExcluded, "generated_source"
		return item
	}

	// Required metadata for each purpose.
	summary := strings.TrimSpace(e.Activity)
	item.VisualSummary = summary
	if summary == "" {
		if item.Purpose == PurposeDaily {
			item.Status, item.Reason = StatusPending, "missing_visual_summary"
			return item
		}
	} else if utf8.RuneCountInString(summary) > maxManifestSummary || strings.ContainsRune(summary, '\x00') {
		item.Status, item.Reason = StatusPending, "invalid_visual_summary"
		return item
	}

	item.OutfitID = strings.TrimSpace(e.Outfit)
	if item.OutfitID == "" {
		item.OutfitID = strings.TrimSpace(extraString(e.Extra, "outfit_id"))
	}
	if item.Purpose == PurposeTryOn && item.OutfitID == "" {
		item.Status, item.Reason = StatusPending, "missing_outfit_id"
		return item
	}
	if len(item.OutfitID) > 128 || strings.ContainsRune(item.OutfitID, '\x00') {
		item.Status, item.Reason = StatusPending, "invalid_outfit_id"
		return item
	}

	item.SceneTag = strings.TrimSpace(e.SceneTag)
	item.Room = strings.TrimSpace(e.Room)
	item.TimeSlot = strings.TrimSpace(e.TimeSlot)
	for name, val := range map[string]string{"scene_tag": item.SceneTag, "room": item.Room, "time_slot": item.TimeSlot} {
		if len(val) > 128 || strings.ContainsRune(val, '\x00') {
			item.Status, item.Reason = StatusPending, "invalid_field:"+name
			return item
		}
	}
	// view is taken only from an explicit legacy camera_source value; never
	// inferred from file names or free-form text.
	switch strings.TrimSpace(extraString(e.Extra, "camera_source")) {
	case "selfie_front", "selfie":
		item.View = "selfie"
	case "pov":
		item.View = "pov"
	case "mirror":
		item.View = "mirror"
	}

	item.MediaType = strings.TrimSpace(e.MediaType)
	ext := strings.ToLower(filepath.Ext(item.RelPath))
	expected, okExt := media.SupportedImageTypes[ext]
	if item.MediaType == "" {
		if ext == ".gif" {
			item.MediaType = "gif"
		} else {
			item.MediaType = "image"
		}
	}
	if item.MediaType != "image" && item.MediaType != "gif" {
		item.Status, item.Reason = StatusPending, "invalid_media_type"
		return item
	}

	tags, tagReason := normalizeTags(e.Tags)
	if tagReason != "" {
		item.Status, item.Reason = StatusPending, tagReason
		return item
	}
	item.Tags = tags

	if item.RelPath == "" {
		item.Status, item.Reason = StatusPending, "missing_file"
		return item
	}
	parts, ok := safeRelParts(item.RelPath)
	if !ok {
		item.Status, item.Reason = StatusRejected, "unsafe_path"
		return item
	}
	if !okExt {
		item.Status, item.Reason = StatusPending, "unsupported_file_type"
		return item
	}
	abs, err := media.UnlinkedPath(assetsDir, parts...)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrLinkedPath):
			item.Status, item.Reason = StatusRejected, "symlink_escape"
		case errors.Is(err, media.ErrOutsideRoot):
			item.Status, item.Reason = StatusRejected, "path_outside_root"
		default:
			item.Status, item.Reason = StatusPending, "invalid_path"
		}
		return item
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			item.Status, item.Reason = StatusPending, "missing_file"
		} else {
			item.Status, item.Reason = StatusPending, "file_unreadable"
		}
		return item
	}
	if info.IsDir() {
		item.Status, item.Reason = StatusPending, "invalid_file"
		return item
	}
	if info.Size() <= 0 {
		item.Status, item.Reason = StatusPending, "invalid_image"
		return item
	}
	if info.Size() > maxPhotoBytes {
		item.Status, item.Reason = StatusPending, "file_too_large"
		return item
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		item.Status, item.Reason = StatusPending, "file_unreadable"
		return item
	}
	digest := sha256.Sum256(data)
	item.SHA256 = hex.EncodeToString(digest[:])
	item.Size = int64(len(data))
	img, err := media.ValidateImageBytes(data, "", false)
	if err != nil {
		item.Status, item.Reason = StatusPending, "invalid_image"
		item.ValidationError = err.Error()
		return item
	}
	if img.Format == "webp" && img.Animated {
		item.Status, item.Reason = StatusPending, "unsupported_image"
		return item
	}
	if expected.Format != img.Format {
		item.Status, item.Reason = StatusPending, "image_extension_mismatch"
		return item
	}
	detectedMedia := "image"
	if img.Format == "gif" && img.Animated {
		detectedMedia = "gif"
	}
	if item.MediaType != detectedMedia {
		item.Status, item.Reason = StatusPending, "media_type_mismatch"
		return item
	}
	item.MediaType = detectedMedia
	item.ContentType = expected.ContentType
	item.AbsPath = abs
	item.Status = StatusReady
	return item
}

func safeRelParts(rel string) ([]string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\:\x00") {
		return nil, false
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.TrimRight(part, " .") == "" {
			return nil, false
		}
		if strings.ContainsAny(part, "\x00") {
			return nil, false
		}
	}
	return parts, true
}

func normalizeTags(in []string) ([]string, string) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if len(t) > 64 || strings.ContainsRune(t, '\x00') {
			return nil, "invalid_tags"
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if len(out) > 50 {
		return nil, "invalid_tags"
	}
	sort.Strings(out)
	return out, ""
}

func findUnregisteredFiles(assetsDir string, referenced map[string]struct{}) []string {
	var out []string
	_ = filepath.WalkDir(assetsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(assetsDir, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		ext := strings.ToLower(filepath.Ext(rel))
		if _, ok := media.SupportedImageTypes[ext]; !ok {
			return nil
		}
		if _, ok := referenced[rel]; !ok {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func sourceRefFor(sourceChar, itemID string) string {
	raw := "legacy-v1:" + sourceChar + ":" + itemID
	if len(raw) <= 256 {
		return raw
	}
	sum := sha256.Sum256([]byte(itemID))
	return "legacy-v1:" + sourceChar + ":sha256:" + hex.EncodeToString(sum[:])
}

func stableKey(kind, sourceChar, itemID string) string {
	raw := "legacy-album-v1:" + kind + ":" + sourceChar
	if itemID != "" {
		raw += ":" + itemID
	}
	if len(raw) <= 200 {
		return raw
	}
	sum := sha256.Sum256([]byte(sourceChar + "\x00" + kind + "\x00" + itemID))
	return "legacy-album-v1:" + kind + ":" + sourceChar + ":h:" + hex.EncodeToString(sum[:16])
}

func extraString(extra map[string]json.RawMessage, key string) string {
	raw, ok := extra[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func extraBool(extra map[string]json.RawMessage, key string) bool {
	raw, ok := extra[key]
	if !ok {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	return false
}
