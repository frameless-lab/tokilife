// Package assets manages manifest.json loading, non-destructive scanning, catalog merging, and asset picking.
package assets

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
)

const DefaultCharacterID = "dafeyu"

// Asset is the normalized runtime representation of a manifest entry.
type Asset struct {
	ID          string
	Source      string
	CharacterID string
	RelPath     string
	AbsPath     string
	Root        string
	MediaType   string
	Room        string
	TimeSlot    string
	Outfit      string
	SceneTag    string
	Activity    string
	Tags        []string
	Guests      []string
	EventTag    string
	Keywords    []string
	Mode        string
	OutfitType  string
	OutfitName  string
	Occasion    string
	OwnerID     string
	Aliases     []string
	PhotoOrigin string
	Extra       map[string]json.RawMessage
}

// ManifestEntry preserves all known fields plus arbitrary unknown JSON fields in Extra.
type ManifestEntry struct {
	ID          string                     `json:"id,omitempty"`
	CharacterID string                     `json:"character_id,omitempty"`
	RelPath     string                     `json:"rel_path,omitempty"`
	MediaType   string                     `json:"media_type,omitempty"`
	Room        string                     `json:"room,omitempty"`
	TimeSlot    string                     `json:"time_slot,omitempty"`
	Outfit      string                     `json:"outfit,omitempty"`
	SceneTag    string                     `json:"scene_tag,omitempty"`
	Activity    string                     `json:"activity,omitempty"`
	Tags        []string                   `json:"tags,omitempty"`
	Guests      []string                   `json:"guests,omitempty"`
	EventTag    string                     `json:"event_tag,omitempty"`
	Keywords    []string                   `json:"keywords,omitempty"`
	Mode        string                     `json:"mode,omitempty"`
	OutfitType  string                     `json:"outfit_type,omitempty"`
	OutfitName  string                     `json:"outfit_name,omitempty"`
	Occasion    string                     `json:"occasion,omitempty"`
	OwnerID     string                     `json:"owner_id,omitempty"`
	Aliases     []string                   `json:"aliases,omitempty"`
	Source      string                     `json:"source,omitempty"`
	Extra       map[string]json.RawMessage `json:"-"`
}

var knownEntryKeys = map[string]bool{
	"id": true, "character_id": true, "rel_path": true, "media_type": true,
	"room": true, "time_slot": true, "outfit": true, "scene_tag": true,
	"activity": true, "tags": true, "guests": true, "event_tag": true,
	"keywords": true, "mode": true, "outfit_type": true, "outfit_name": true,
	"occasion": true, "owner_id": true, "aliases": true, "source": true,
}

// UnmarshalJSON decodes known fields and captures all unknown fields into Extra.
func (e *ManifestEntry) UnmarshalJSON(data []byte) error {
	type alias ManifestEntry
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*e = ManifestEntry(a)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	e.Extra = make(map[string]json.RawMessage)
	for k, v := range raw {
		if !knownEntryKeys[k] {
			e.Extra[k] = v
		}
	}
	return nil
}

// MarshalJSON encodes all known fields merged with preserved Extra fields.
func (e ManifestEntry) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(e.Extra)+20)
	for k, v := range e.Extra {
		out[k] = v
	}
	out["id"] = e.ID
	if e.CharacterID != "" {
		out["character_id"] = e.CharacterID
	}
	out["rel_path"] = e.RelPath
	out["media_type"] = e.MediaType
	out["room"] = e.Room
	out["time_slot"] = e.TimeSlot
	out["outfit"] = e.Outfit
	out["scene_tag"] = e.SceneTag
	out["activity"] = e.Activity
	if e.Tags == nil {
		out["tags"] = []string{}
	} else {
		out["tags"] = e.Tags
	}
	if e.Guests == nil {
		out["guests"] = []string{}
	} else {
		out["guests"] = e.Guests
	}
	out["event_tag"] = e.EventTag
	if e.Keywords == nil {
		out["keywords"] = []string{}
	} else {
		out["keywords"] = e.Keywords
	}
	if e.Mode != "" {
		out["mode"] = e.Mode
	}
	if e.OutfitType != "" {
		out["outfit_type"] = e.OutfitType
	}
	if e.OutfitName != "" {
		out["outfit_name"] = e.OutfitName
	}
	if e.Occasion != "" {
		out["occasion"] = e.Occasion
	}
	if e.OwnerID != "" {
		out["owner_id"] = e.OwnerID
	}
	if len(e.Aliases) > 0 {
		out["aliases"] = e.Aliases
	}
	if e.Source != "" {
		out["source"] = e.Source
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ManifestFile represents the top-level manifest.json structure with Extra preservation.
type ManifestFile struct {
	Version       string                     `json:"version"`
	GeneratedAt   string                     `json:"generated_at,omitempty"`
	ExcludedPaths []string                   `json:"excluded_paths,omitempty"`
	Items         []ManifestEntry            `json:"items"`
	TryOnItems    []ManifestEntry            `json:"try_on_items,omitempty"`
	Extra         map[string]json.RawMessage `json:"-"`
}

var knownManifestKeys = map[string]bool{
	"version": true, "generated_at": true, "excluded_paths": true,
	"items": true, "try_on_items": true,
}

func (m *ManifestFile) UnmarshalJSON(data []byte) error {
	type alias ManifestFile
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*m = ManifestFile(a)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Extra = make(map[string]json.RawMessage)
	for k, v := range raw {
		if !knownManifestKeys[k] {
			m.Extra[k] = v
		}
	}
	return nil
}

func (m ManifestFile) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(m.Extra)+5)
	for k, v := range m.Extra {
		out[k] = v
	}
	ver := m.Version
	if ver == "" {
		ver = "1.0"
	}
	out["version"] = ver
	if m.GeneratedAt != "" {
		out["generated_at"] = m.GeneratedAt
	}
	if len(m.ExcludedPaths) > 0 {
		out["excluded_paths"] = m.ExcludedPaths
	}
	if m.Items == nil {
		out["items"] = []ManifestEntry{}
	} else {
		out["items"] = m.Items
	}
	if len(m.TryOnItems) > 0 {
		out["try_on_items"] = m.TryOnItems
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

var slotSepRe = regexp.MustCompile(`[\s\-]+`)

// NormalizeTimeSlot maps directory or legacy time_slot aliases into day | evening | late_night.
func NormalizeTimeSlot(raw string) string {
	s := slotSepRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "_")
	switch s {
	case "morning", "afternoon", "noon", "daytime", "day":
		return "day"
	case "evening", "dusk", "sunset":
		return "evening"
	case "night", "night_lamp", "late_night", "latenight", "midnight":
		return "late_night"
	default:
		if s == "" {
			return "day"
		}
		return s
	}
}

// MediaResolver resolves a relative POSIX path inside assetsDir into an absolute path.
type MediaResolver func(assetsDir, rawRel string) (string, bool)

// LoadManifestOptions configures manifest loading and filtering.
type LoadManifestOptions struct {
	ManifestPath       string
	ResolveMedia       MediaResolver
	DefaultCharacterID string
	FilterCharacterID  string
}

// LoadManifest reads manifest.json (or legacy album_manifest.json) and returns normalized Assets.
func LoadManifest(assetsDir string, opts LoadManifestOptions) []Asset {
	defaultCID := strings.TrimSpace(opts.DefaultCharacterID)
	if defaultCID == "" {
		defaultCID = DefaultCharacterID
	}
	manifestPath := opts.ManifestPath
	if manifestPath == "" {
		manifestPath = filepath.Join(assetsDir, "manifest.json")
	} else if !filepath.IsAbs(manifestPath) {
		manifestPath = filepath.Join(assetsDir, manifestPath)
	}
	if !isRegularFile(manifestPath) {
		legacyPath := filepath.Join(assetsDir, "album_manifest.json")
		if !isRegularFile(legacyPath) {
			return nil
		}
		manifestPath = legacyPath
	}

	rawBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil
	}
	rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})

	var mf ManifestFile
	if err := json.Unmarshal(rawBytes, &mf); err != nil {
		return nil
	}

	entries := make([]ManifestEntry, 0, len(mf.Items)+len(mf.TryOnItems))
	entries = append(entries, mf.Items...)
	for _, preview := range mf.TryOnItems {
		preview.Mode = "try_on"
		entries = append(entries, preview)
	}

	normalized := make([]Asset, 0, len(entries))
	for _, entry := range entries {
		rawRel := entry.RelPath
		if rawRel == "" {
			rawRel = extraString(entry.Extra, "file")
		}
		rawRel = strings.ReplaceAll(rawRel, "\\", "/")
		rel := strings.TrimLeft(rawRel, "/")
		if rel == "" {
			continue
		}

		var absPath string
		if opts.ResolveMedia == nil {
			joined := filepath.Join(assetsDir, filepath.FromSlash(rel))
			if abs, err := filepath.Abs(joined); err == nil {
				if eval, err := filepath.EvalSymlinks(abs); err == nil {
					abs = eval
				}
				absPath = abs
			}
			if !isRegularFile(absPath) {
				continue
			}
		} else {
			p, ok := opts.ResolveMedia(assetsDir, rawRel)
			if !ok || !isRegularFile(p) {
				continue
			}
			absPath = p
		}

		room := strings.TrimSpace(entry.Room)
		if room == "" {
			if extraString(entry.Extra, "category") == "delta-trip" {
				room = "black_site"
			} else {
				room = "home"
			}
		}

		timeSlot := "day"
		if strings.TrimSpace(entry.TimeSlot) != "" {
			timeSlot = NormalizeTimeSlot(entry.TimeSlot)
		} else if legacySlots := extraStringSlice(entry.Extra, "time_slots"); len(legacySlots) > 0 {
			timeSlot = NormalizeTimeSlot(legacySlots[0])
		}

		outfit := strings.TrimSpace(entry.Outfit)
		if outfit == "" {
			outfit = strings.TrimSpace(extraString(entry.Extra, "outfit_id"))
		}
		if outfit == "" {
			outfit = "default"
		}

		mediaType := strings.TrimSpace(entry.MediaType)
		if mediaType == "" {
			if strings.HasSuffix(strings.ToLower(rel), ".gif") {
				mediaType = "gif"
			} else {
				mediaType = "image"
			}
		}

		activity := strings.TrimSpace(entry.Activity)
		if activity == "" {
			activity = strings.TrimSpace(extraString(entry.Extra, "caption"))
		}

		tags := cleanStrings(entry.Tags)
		if len(tags) == 0 {
			tags = cleanStrings(extraStringSlice(entry.Extra, "scene_tags"))
		}
		guests := cleanStrings(entry.Guests)
		eventTag := strings.TrimSpace(entry.EventTag)
		keywords := cleanStrings(entry.Keywords)

		rawSceneTag := strings.TrimSpace(entry.SceneTag)
		var sceneTag string
		if rawSceneTag != "" {
			sceneTag = taxonomy.NormalizeSceneTag(rawSceneTag)
		} else {
			inferArgs := make([]string, 0, 2+len(tags))
			inferArgs = append(inferArgs, rel, activity)
			inferArgs = append(inferArgs, tags...)
			sceneTag = taxonomy.InferSceneTag("default", inferArgs...)
		}

		id := strings.TrimSpace(entry.ID)
		if id == "" {
			id = rel
		}

		cid := strings.TrimSpace(entry.CharacterID)
		if cid == "" {
			cid = defaultCID
		}

		mode := entry.Mode
		if mode == "" {
			mode = "daily"
		}
		outfitType := entry.OutfitType
		if outfitType == "" {
			outfitType = "daily"
		}

		normalized = append(normalized, Asset{
			ID:          id,
			Source:      strings.TrimSpace(entry.Source),
			CharacterID: cid,
			RelPath:     rel,
			AbsPath:     absPath,
			Root:        assetsDir,
			MediaType:   mediaType,
			Room:        room,
			TimeSlot:    timeSlot,
			Outfit:      outfit,
			SceneTag:    sceneTag,
			Activity:    activity,
			Tags:        tags,
			Guests:      guests,
			EventTag:    eventTag,
			Keywords:    keywords,
			Mode:        mode,
			OutfitType:  outfitType,
			OutfitName:  strings.TrimSpace(entry.OutfitName),
			Occasion:    strings.ToLower(strings.TrimSpace(entry.Occasion)),
			OwnerID:     strings.TrimSpace(entry.OwnerID),
			Aliases:     cleanStrings(entry.Aliases),
			Extra:       entry.Extra,
		})
	}

	if opts.FilterCharacterID != "" {
		target := strings.TrimSpace(opts.FilterCharacterID)
		filtered := make([]Asset, 0, len(normalized))
		for _, it := range normalized {
			if it.CharacterID == target {
				filtered = append(filtered, it)
			}
		}
		return filtered
	}
	return normalized
}

// LoadCatalog loads both original and generated manifests for a character, matching service/media.py:load_catalog.
func LoadCatalog(cfg *config.ServiceConfig, characterID, ownerID, baseCharacterID string) (map[string]Asset, error) {
	templateID := baseCharacterID
	if templateID == "" {
		if _, ok := cfg.Characters[characterID]; ok {
			templateID = characterID
		} else {
			templateID = cfg.DefaultCharacterID()
		}
	}
	charCfg, ok := cfg.Characters[templateID]
	if !ok {
		return nil, os.ErrNotExist
	}

	originalManifest := charCfg.ManifestPath
	if originalManifest == "" {
		managedManifest, err := cfg.ManagedPath("manifests", templateID+".json")
		if err != nil {
			return nil, err
		}
		if isRegularFile(managedManifest) {
			originalManifest = managedManifest
		} else {
			originalManifest = filepath.Join(charCfg.AssetsDir, "manifest.json")
		}
	}

	type sourceSpec struct {
		kind     string
		root     string
		manifest string
	}
	sources := []sourceSpec{
		{kind: "original", root: charCfg.AssetsDir, manifest: originalManifest},
	}
	if generatedRoot, err := cfg.ManagedPath("generated", characterID); err == nil {
		if genManifest, err := media.UnlinkedPath(generatedRoot, "manifest.json"); err == nil {
			sources = append(sources, sourceSpec{kind: "generated", root: generatedRoot, manifest: genManifest})
		}
	}

	catalog := make(map[string]Asset)
	for _, src := range sources {
		items := LoadManifest(src.root, LoadManifestOptions{
			ManifestPath:       src.manifest,
			ResolveMedia:       media.ResolveMedia,
			DefaultCharacterID: templateID,
			FilterCharacterID:  characterID,
		})
		for _, item := range items {
			if src.kind == "generated" && item.OwnerID != "" && ownerID != "" && item.OwnerID != ownerID {
				continue
			}
			itemID := item.ID
			if existing, exists := catalog[itemID]; exists && existing.AbsPath == item.AbsPath {
				continue
			}
			if _, exists := catalog[itemID]; exists || itemID == "." || itemID == ".." {
				sum := sha256.Sum256([]byte(src.kind + "/" + item.RelPath))
				itemID = "asset-" + hex.EncodeToString(sum[:])
				for {
					existing, dup := catalog[itemID]
					if !dup || existing.AbsPath == item.AbsPath {
						break
					}
					itemID = "asset-" + itemID
				}
			}
			if _, exists := catalog[itemID]; exists {
				continue
			}
			item.ID = itemID
			item.Root = src.root
			if src.kind == "generated" {
				item.PhotoOrigin = "automatic"
			} else if item.Source == "studio" || item.Source == "dsh-image-gen" {
				item.PhotoOrigin = item.Source
			} else {
				item.PhotoOrigin = "album"
			}
			if strings.HasSuffix(strings.ToLower(item.AbsPath), ".gif") {
				item.MediaType = "gif"
			} else {
				item.MediaType = "image"
			}
			catalog[itemID] = item
		}
	}
	return catalog, nil
}

// WriteManifestAtomic serializes ManifestFile cleanly (UTF-8 without BOM) and writes atomically.
func WriteManifestAtomic(outPath string, mf ManifestFile) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(mf); err != nil {
		return err
	}
	return media.WriteBytesAtomic(outPath, buf.Bytes())
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func cleanStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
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

func extraStringSlice(extra map[string]json.RawMessage, key string) []string {
	raw, ok := extra[key]
	if !ok {
		return nil
	}
	var s []string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return nil
}
